package public

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeToken matches the Cloudflare token format check; it is no real token.
const fakeToken = "cfut_" + "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"

const (
	tunnelID    = "6ff42ae2-765d-4adf-8112-31c55c1551ef"
	tunnel      = tunnelID + ".cfargotunnel.com"
	otherTunnel = "0b6c8a1e-5c3f-4e7a-9d2b-1f0e8a7c6d5b.cfargotunnel.com"
)

// fakeCloudflare is the slice of Cloudflare's v4 API libdns's provider uses here: list zones,
// list a zone's records (whole, or filtered by type, name and content.exact), create a record
// and delete one by ID. It records every write and fails the test on any other request, a PATCH
// above all: serve never updates a record.
type fakeCloudflare struct {
	t       *testing.T
	mu      sync.Mutex
	zones   map[string]string // id -> name
	records []fakeRecord
	writes  []string // "POST <name> <content> proxied=<bool>" or "DELETE <name> <content>"
	auth    map[string]bool
	fail    int // when non-zero, every request answers this status
	nextID  int
}

type fakeRecord struct {
	ID      string `json:"id"`
	ZoneID  string `json:"zone_id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	TTL     int    `json:"ttl"`
}

func newFake(t *testing.T, records ...fakeRecord) (*fakeCloudflare, *rewriter) {
	f := &fakeCloudflare{t: t, zones: map[string]string{"z1": "example.dev", "z2": "other.dev"}, auth: map[string]bool{}}
	f.records = append([]fakeRecord{
		{ID: "r-www", ZoneID: "z1", Type: "A", Name: "www.example.dev", Content: "203.0.113.5", TTL: 1},
		{ID: "r-txt", ZoneID: "z1", Type: "TXT", Name: "example.dev", Content: `"keep me"`, TTL: 1},
		{ID: "r-twin", ZoneID: "z1", Type: "A", Name: "*.machine.example.dev", Content: "100.64.0.10", TTL: 1},
	}, records...)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	base, _ := url.Parse(srv.URL)
	return f, &rewriter{base: base}
}

func cname(id, name, target string) fakeRecord {
	return fakeRecord{ID: id, ZoneID: "z1", Type: "CNAME", Name: name, Content: target, Proxied: true, TTL: 1}
}

// rewriter sends libdns's requests for https://api.cloudflare.com to the fake instead.
type rewriter struct{ base *url.URL }

func (r *rewriter) Do(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "api.cloudflare.com" {
		return nil, fmt.Errorf("request to %s, not api.cloudflare.com", req.URL.Host)
	}
	req.URL.Scheme, req.URL.Host = r.base.Scheme, r.base.Host
	return http.DefaultClient.Do(req)
}

func (f *fakeCloudflare) reply(w http.ResponseWriter, status int, result any, n int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{
		"success": status < 400, "result": result, "errors": []any{},
		"result_info": map[string]int{"page": 1, "per_page": 100, "count": n, "total_count": n},
	})
}

func (f *fakeCloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth[r.Header.Get("Authorization")] = true
	if f.fail != 0 {
		w.WriteHeader(f.fail)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []map[string]any{{"code": 10000, "message": "Authentication error"}}})
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/client/v4/"), "/")
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "zones":
		var zones []map[string]string
		for id, name := range f.zones {
			if q.Get("name") == "" || q.Get("name") == name {
				zones = append(zones, map[string]string{"id": id, "name": name})
			}
		}
		f.reply(w, 200, zones, len(zones))
	case r.Method == http.MethodGet && len(parts) == 3 && parts[2] == "dns_records":
		recs := []fakeRecord{}
		for _, rec := range f.records {
			if rec.ZoneID == parts[1] && (q.Get("type") == "" || q.Get("type") == rec.Type) &&
				(q.Get("name") == "" || q.Get("name") == rec.Name) &&
				(q.Get("content.exact") == "" || q.Get("content.exact") == rec.Content) {
				recs = append(recs, rec)
			}
		}
		f.reply(w, 200, recs, len(recs))
	case r.Method == http.MethodPost && len(parts) == 3 && parts[2] == "dns_records":
		var rec fakeRecord
		json.NewDecoder(r.Body).Decode(&rec)
		if zone := f.zones[parts[1]]; !strings.HasSuffix(rec.Name, "."+zone) {
			rec.Name += "." + zone // the API takes a name relative to the zone
		}
		f.nextID++
		rec.ID, rec.ZoneID = fmt.Sprintf("new-%d", f.nextID), parts[1]
		f.records = append(f.records, rec)
		f.writes = append(f.writes, fmt.Sprintf("POST %s %s %s proxied=%v", rec.Type, rec.Name, rec.Content, rec.Proxied))
		f.reply(w, 200, rec, 1)
	case r.Method == http.MethodDelete && len(parts) == 4 && parts[2] == "dns_records":
		i := slices.IndexFunc(f.records, func(rec fakeRecord) bool { return rec.ID == parts[3] })
		if i < 0 {
			f.reply(w, 404, nil, 0)
			return
		}
		f.writes = append(f.writes, "DELETE "+f.records[i].Name+" "+f.records[i].Content)
		f.records = slices.Delete(f.records, i, i+1)
		f.reply(w, 200, map[string]string{"id": parts[3]}, 1)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		f.reply(w, 404, nil, 0)
	}
}

func (f *fakeCloudflare) snapshot() ([]fakeRecord, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.records), slices.Clone(f.writes)
}

// removeByHand deletes the record named name, as someone in the Cloudflare dashboard would.
func (f *fakeCloudflare) removeByHand(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = slices.DeleteFunc(f.records, func(r fakeRecord) bool { return r.Name == name })
}

type testReconciler struct {
	*Reconciler
	want []string
	logs []string
}

// newReconciler is a Reconciler with a fake token in a temp dir and records file stateDir/RecordsFile.
func newReconciler(t *testing.T, client *rewriter, stateDir string) *testReconciler {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "cloudflare-token")
	if err := os.WriteFile(tokenFile, []byte(fakeToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr := &testReconciler{}
	tr.Reconciler = &Reconciler{
		Suffix:      "example.dev",
		TokenFile:   tokenFile,
		TunnelID:    tunnelID,
		RecordsFile: filepath.Join(stateDir, RecordsFile),
		Names:       func() ([]string, error) { return slices.Clone(tr.want), nil },
		HTTPClient:  client,
		Logf:        func(format string, args ...any) { tr.logs = append(tr.logs, fmt.Sprintf(format, args...)) },
	}
	return tr
}

func (tr *testReconciler) created(t *testing.T) []string {
	t.Helper()
	names, err := LoadRecords(tr.RecordsFile)
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func noToken(t *testing.T, f *fakeCloudflare, logs []string) {
	t.Helper()
	for _, l := range logs {
		if strings.Contains(l, fakeToken) {
			t.Errorf("log quotes the token: %q", l)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.auth["Bearer "+fakeToken] || len(f.auth) != 1 {
		t.Errorf("Authorization headers = %v, want the token's only", f.auth)
	}
}

// untouched fails unless every record of before is still in after, unchanged.
func untouched(t *testing.T, before, after []fakeRecord, except ...string) {
	t.Helper()
	for _, b := range before {
		if slices.Contains(except, b.Name) {
			continue
		}
		if i := slices.IndexFunc(after, func(r fakeRecord) bool { return r.ID == b.ID }); i < 0 || after[i] != b {
			t.Errorf("record %s (%s) changed or vanished", b.ID, b.Name)
		}
	}
}

// Creating: a proxied CNAME to the tunnel for each public name, listed in the created-records
// list; a second tick with nothing changed writes nothing.
func TestReconcileCreates(t *testing.T) {
	f, client := newFake(t)
	before, _ := f.snapshot()
	r := newReconciler(t, client, t.TempDir())
	r.want = []string{"web-my-branch.example.dev", "app.example.dev"}
	r.Tick(context.Background())
	r.Tick(context.Background())

	recs, writes := f.snapshot()
	want := []string{
		"POST CNAME app.example.dev " + tunnel + " proxied=true",
		"POST CNAME web-my-branch.example.dev " + tunnel + " proxied=true",
	}
	if !slices.Equal(writes, want) {
		t.Errorf("writes = %q, want %q", writes, want)
	}
	if got := r.created(t); !slices.Equal(got, []string{"app.example.dev", "web-my-branch.example.dev"}) {
		t.Errorf("created-records list = %q", got)
	}
	untouched(t, before, recs)
	noToken(t, f, r.logs)
	if want := "web-my-branch.example.dev -> " + tunnel + " (proxied CNAME created)"; !slices.Contains(r.logs, want) {
		t.Errorf("logs = %q, want %q", r.logs, want)
	}
}

// Deleting: only a listed name whose record still targets this tunnel is deleted. A listed
// name now pointing elsewhere, or already gone, leaves the list without a write; a record made
// by hand for this tunnel and never listed survives.
func TestReconcileDeletesOnlyItsOwn(t *testing.T) {
	f, client := newFake(t,
		cname("r-ours", "ours.example.dev", tunnel),
		cname("r-moved", "moved.example.dev", otherTunnel),
		cname("r-hand", "hand.example.dev", tunnel),
	)
	before, _ := f.snapshot()
	state := t.TempDir()
	if err := saveRecords(filepath.Join(state, RecordsFile), []string{"ours.example.dev", "moved.example.dev", "gone.example.dev"}); err != nil {
		t.Fatal(err)
	}
	r := newReconciler(t, client, state)
	r.Tick(context.Background())

	recs, writes := f.snapshot()
	if want := []string{"DELETE ours.example.dev " + tunnel}; !slices.Equal(writes, want) {
		t.Errorf("writes = %q, want %q", writes, want)
	}
	untouched(t, before, recs, "ours.example.dev")
	if got := r.created(t); len(got) != 0 {
		t.Errorf("created-records list = %q, want empty", got)
	}
	noToken(t, f, r.logs)
}

// Conflicts: a wanted name that already has any other record (an A record, a CNAME to another
// tunnel) is never written, and is logged once however many ticks see it.
func TestReconcileConflict(t *testing.T) {
	f, client := newFake(t, cname("r-taken", "taken.example.dev", otherTunnel))
	before, _ := f.snapshot()
	r := newReconciler(t, client, t.TempDir())
	r.want = []string{"www.example.dev", "taken.example.dev"}
	r.Tick(context.Background())
	r.Tick(context.Background())

	recs, writes := f.snapshot()
	if len(writes) != 0 {
		t.Errorf("writes = %q, want none", writes)
	}
	untouched(t, before, recs)
	if len(r.logs) != 2 || !strings.Contains(r.logs[0], "conflict: taken.example.dev already has CNAME "+otherTunnel) ||
		!strings.Contains(r.logs[1], "conflict: www.example.dev already has A 203.0.113.5") {
		t.Errorf("logs = %q, want one conflict line per name", r.logs)
	}
	if got := r.created(t); len(got) != 0 {
		t.Errorf("created-records list = %q, want empty", got)
	}
}

// A hand-made record for this tunnel at a wanted name is used as it is, never listed, and so
// never deleted when the route stops being public.
func TestReconcileKeepsHandMadeRecord(t *testing.T) {
	f, client := newFake(t, cname("r-hand", "hand.example.dev", tunnel))
	before, _ := f.snapshot()
	r := newReconciler(t, client, t.TempDir())
	r.want = []string{"hand.example.dev"}
	r.Tick(context.Background())
	r.want = nil
	r.Tick(context.Background())

	recs, writes := f.snapshot()
	if len(writes) != 0 {
		t.Errorf("writes = %q, want none", writes)
	}
	untouched(t, before, recs)
	if len(r.logs) != 1 || !strings.Contains(r.logs[0], "serve did not create it") {
		t.Errorf("logs = %q", r.logs)
	}
}

// A failed API call is logged once, without the token, and retried by the next tick.
func TestReconcileFailureLogsOnceAndRetries(t *testing.T) {
	f, client := newFake(t)
	r := newReconciler(t, client, t.TempDir())
	r.want = []string{"web.example.dev"}
	f.fail = http.StatusForbidden
	r.Tick(context.Background())
	r.Tick(context.Background())
	if len(r.logs) != 1 || !strings.Contains(r.logs[0], "HTTP 403") || !strings.Contains(r.logs[0], "retrying in 3m0s") {
		t.Fatalf("logs = %q, want one line for the API failure", r.logs)
	}

	f.mu.Lock()
	f.fail = 0
	f.mu.Unlock()
	r.Tick(context.Background())
	if _, writes := f.snapshot(); len(writes) != 1 || !strings.HasPrefix(writes[0], "POST CNAME web.example.dev") {
		t.Errorf("writes = %q, want the retry's create", writes)
	}
	noToken(t, f, r.logs)
}

// The token reaches no log even when the API's error quotes it.
func TestReconcileRedactsToken(t *testing.T) {
	f, client := newFake(t)
	f.zones = map[string]string{"z2": "other.dev"}
	r := newReconciler(t, client, t.TempDir())
	r.Suffix = fakeToken + ".example.dev" // a suffix no zone holds, so the error quotes it
	r.want = []string{"web.example.dev"}
	r.Tick(context.Background())
	if len(r.logs) != 1 || strings.Contains(r.logs[0], fakeToken) || !strings.Contains(r.logs[0], "[redacted token]") {
		t.Errorf("logs = %q, want the token redacted", r.logs)
	}
}

// The created-records list survives a serve restart: a new Reconciler on the same state dir
// re-creates a listed record deleted by hand, deletes a listed one no longer wanted, and never
// deletes a name taken off the list by hand.
func TestRecordsSurviveRestart(t *testing.T) {
	f, client := newFake(t)
	state := t.TempDir()
	first := newReconciler(t, client, state)
	first.want = []string{"a.example.dev", "b.example.dev", "c.example.dev"}
	first.Tick(context.Background())

	// serve restarts; meanwhile a.example.dev's record is deleted in the dashboard, and
	// c.example.dev is taken off the list by hand.
	f.removeByHand("a.example.dev")
	if err := saveRecords(first.RecordsFile, []string{"a.example.dev", "b.example.dev"}); err != nil {
		t.Fatal(err)
	}
	second := newReconciler(t, client, state)
	second.want = []string{"a.example.dev", "b.example.dev", "c.example.dev"}
	second.Tick(context.Background())
	if _, writes := f.snapshot(); len(writes) != 4 || writes[3] != "POST CNAME a.example.dev "+tunnel+" proxied=true" {
		t.Errorf("writes = %q, want a.example.dev re-created", writes)
	}

	second.want = nil // every route goes down
	second.Tick(context.Background())
	recs, writes := f.snapshot()
	if want := []string{"DELETE a.example.dev " + tunnel, "DELETE b.example.dev " + tunnel}; !slices.Equal(writes[4:], want) {
		t.Errorf("writes = %q, want %q", writes[4:], want)
	}
	if !slices.ContainsFunc(recs, func(r fakeRecord) bool { return r.Name == "c.example.dev" }) {
		t.Error("c.example.dev, off the list, was deleted")
	}
	if got := second.created(t); len(got) != 0 {
		t.Errorf("created-records list = %q, want empty", got)
	}
}

// Run reconciles at start and again as soon as the registered public names change, as "up" and
// "down" change them, without waiting for Interval.
func TestRunFollowsRegistrations(t *testing.T) {
	f, client := newFake(t)
	r := newReconciler(t, client, t.TempDir())
	var mu sync.Mutex
	want := []string{"web.example.dev"}
	r.Names = func() ([]string, error) { mu.Lock(); defer mu.Unlock(); return slices.Clone(want), nil }
	r.Logf = func(string, ...any) {}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	waitWrites := func(n int) []string {
		t.Helper()
		for range 100 {
			if _, writes := f.snapshot(); len(writes) >= n {
				return writes
			}
			sleep()
		}
		_, writes := f.snapshot()
		t.Fatalf("writes = %q, want %d", writes, n)
		return nil
	}
	waitWrites(1)
	mu.Lock()
	want = nil
	mu.Unlock()
	if writes := waitWrites(2); writes[1] != "DELETE web.example.dev "+tunnel {
		t.Errorf("writes = %q, want the record deleted after the route went down", writes)
	}
}

func sleep() { time.Sleep(100 * time.Millisecond) }
