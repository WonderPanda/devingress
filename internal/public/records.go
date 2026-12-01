package public

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/libdns/cloudflare"
	"github.com/libdns/libdns"

	"github.com/WonderPanda/devingress/internal/remote"
)

// RecordsFile is serve's created-records list, in the state dir: the public names whose CNAME
// serve created. serve deletes a record only when its name is listed here and it still targets
// this machine's tunnel.
const RecordsFile = "public-records.json"

type recordsFile struct {
	Names []string `json:"names"`
}

// LoadRecords reads the created-records list at path; a missing file is an empty list.
func LoadRecords(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f recordsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return f.Names, nil
}

func saveRecords(path string, names []string) error {
	slices.Sort(names)
	data, err := json.MarshalIndent(recordsFile{Names: append([]string{}, names...)}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// cloudflareAPI, when set, is where requests for api.cloudflare.com go instead. The e2e tests set
// it with -ldflags -X to point serve at a fake API; nothing else changes it.
var cloudflareAPI = ""

// apiClient sends libdns's requests to cloudflareAPI.
type apiClient struct{ base *url.URL }

func (c apiClient) Do(req *http.Request) (*http.Response, error) {
	req.URL.Scheme, req.URL.Host = c.base.Scheme, c.base.Host
	return http.DefaultClient.Do(req)
}

// Reconciler keeps one proxied CNAME, <name> -> <TunnelID>.cfargotunnel.com, for each public name
// Names returns, in the Cloudflare zone holding Suffix. It creates a missing record and records
// its name in RecordsFile; it deletes a record only when the name is in that file and the record
// still targets the tunnel. Any other record at a wanted name is a conflict, logged and left
// alone. API failures are logged once and retried on the next tick.
type Reconciler struct {
	Suffix      string
	TokenFile   string
	TunnelID    string
	RecordsFile string                   // absolute path of the created-records list
	Names       func() ([]string, error) // the public names of the registered routes
	HTTPClient  cloudflare.HTTPClient    // nil: http.DefaultClient
	Logf        func(format string, args ...any)

	want     []string          // the names the last tick reconciled
	lastFail string            // the failure last logged, so a repeat is not logged again
	noted    map[string]string // per name, the conflict or note last logged
}

// Interval is how often Run reconciles in full, re-creating a record deleted by hand. Poll is how
// often it checks the registered routes for a change of public names, which "up" and "down" make.
const (
	Interval = 3 * time.Minute
	Poll     = 2 * time.Second
)

// Run reconciles now, again whenever the registered public names change, and every Interval,
// until ctx is done.
func (r *Reconciler) Run(ctx context.Context) {
	full, poll := time.NewTicker(Interval), time.NewTicker(Poll)
	defer full.Stop()
	defer poll.Stop()
	r.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-full.C:
			r.Tick(ctx)
		case <-poll.C:
			if want, err := r.names(); err == nil && !slices.Equal(want, r.want) {
				r.Tick(ctx)
			}
		}
	}
}

func (r *Reconciler) names() ([]string, error) {
	names, err := r.Names()
	if err != nil {
		return nil, err
	}
	for i, n := range names {
		names[i] = strings.ToLower(n)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func (r *Reconciler) target() string { return r.TunnelID + ".cfargotunnel.com" }

// Tick makes the zone match the registered public names, as far as the ownership rules allow.
func (r *Reconciler) Tick(ctx context.Context) {
	want, err := r.names()
	if err != nil {
		r.fail("read the registered routes: "+err.Error(), "")
		return
	}
	r.want = want
	token, err := remote.ReadToken(r.TokenFile)
	if err != nil {
		r.fail(err.Error(), "")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := r.reconcile(ctx, token, want); err != nil {
		r.fail(err.Error()+"; retrying in "+Interval.String(), token)
		return
	}
	r.lastFail = ""
}

func (r *Reconciler) reconcile(ctx context.Context, token string, want []string) error {
	client := r.HTTPClient
	if client == nil && cloudflareAPI != "" {
		base, err := url.Parse(cloudflareAPI)
		if err != nil {
			return err
		}
		client = apiClient{base}
	}
	p := &cloudflare.Provider{APIToken: token, HTTPClient: client}
	zone, err := remote.Zone(ctx, p, r.Suffix)
	if err != nil {
		return err
	}
	recs, err := p.GetRecords(ctx, zone)
	if err != nil {
		return fmt.Errorf("list the records of %s: %w", zone, err)
	}
	byName := map[string][]libdns.RR{}
	for _, rec := range recs {
		rr := rec.RR()
		name := zone
		if rr.Name != "@" && rr.Name != "" {
			name = strings.ToLower(rr.Name) + "." + zone
		}
		byName[name] = append(byName[name], rr)
	}
	// Re-read on every tick, so a name taken off the list by hand is never deleted.
	created, err := LoadRecords(r.RecordsFile)
	if err != nil {
		return err
	}
	ours := func(rrs []libdns.RR) bool {
		return len(rrs) == 1 && rrs[0].Type == "CNAME" && strings.EqualFold(strings.TrimSuffix(rrs[0].Data, "."), r.target())
	}
	relative := func(name string) string { return strings.TrimSuffix(name, "."+zone) }

	for _, name := range slices.Clone(created) {
		if slices.Contains(want, name) {
			continue
		}
		rrs := byName[name]
		switch {
		case len(rrs) == 0:
			r.Logf("%s is no longer public, and its record is already gone", name)
		case ours(rrs):
			rec := libdns.CNAME{Name: relative(name), Target: r.target()}
			if _, err := p.DeleteRecords(ctx, zone, []libdns.Record{rec}); err != nil {
				return fmt.Errorf("delete %s CNAME %s: %w", name, r.target(), err)
			}
			r.Logf("%s is no longer public: deleted its CNAME", name)
		default:
			r.Logf("%s is no longer public, but its record no longer targets this tunnel: left in place, and off the created-records list", name)
		}
		created = slices.DeleteFunc(created, func(n string) bool { return n == name })
		if err := saveRecords(r.RecordsFile, created); err != nil {
			return err
		}
		delete(r.noted, name)
	}

	for _, name := range want {
		rrs := byName[name]
		switch {
		case len(rrs) == 0:
			rec := libdns.CNAME{Name: relative(name), Target: r.target()}
			if _, err := p.AppendRecords(ctx, zone, []libdns.Record{rec}); err != nil {
				return fmt.Errorf("create %s CNAME %s: %w", name, r.target(), err)
			}
			// Saved after the create: a crash between the two leaves a record serve does not own,
			// never one it deletes wrongly.
			if !slices.Contains(created, name) {
				created = append(created, name)
				if err := saveRecords(r.RecordsFile, created); err != nil {
					return err
				}
			}
			r.Logf("%s -> %s (proxied CNAME created)", name, r.target())
			delete(r.noted, name)
		case ours(rrs) && slices.Contains(created, name):
			delete(r.noted, name)
		case ours(rrs):
			r.note(name, fmt.Sprintf("%s already targets this tunnel, but serve did not create it: it is used, and never deleted", name))
		default:
			var have []string
			for _, rr := range rrs {
				have = append(have, rr.Type+" "+rr.Data)
			}
			r.note(name, fmt.Sprintf("conflict: %s already has %s, so serve does not publish it there; delete that record, or rename the route",
				name, strings.Join(have, ", ")))
		}
	}
	return nil
}

// note logs msg for name unless it was the last thing logged for name.
func (r *Reconciler) note(name, msg string) {
	if r.noted == nil {
		r.noted = map[string]string{}
	}
	if r.noted[name] != msg {
		r.Logf("%s", msg)
		r.noted[name] = msg
	}
}

func (r *Reconciler) fail(msg, token string) {
	msg = remote.Redact(msg, token)
	if msg != r.lastFail {
		r.Logf("%s", msg)
		r.lastFail = msg
	}
}
