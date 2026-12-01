//go:build e2e

package e2e

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	pubSuffix = "example.dev"
	pubTunnel = "6ff42ae2-765d-4adf-8112-31c55c1551ef"
	pubAUD    = "aud-e2e"
	// The [public.audiences] tags of audiences work and personal.
	workAUD     = "aud-e2e-work"
	personalAUD = "aud-e2e-personal"
	// pubToken matches the Cloudflare token format check; it is no real token.
	pubToken = "cfut_" + "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
)

// TestPublic runs a serve with [public], built so that the Access team domain and the
// Cloudflare API are local fakes (-ldflags -X; the shipped binary has the real ones), and checks
// the public listener end to end: what cloudflared would forward, with and without a valid
// Access token, and the CNAMEs serve keeps. No cloudflared, no Cloudflare.
func TestPublic(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	access := newAccessFake(t, key)
	api := newDNSFake(t)

	publicBin := filepath.Join(t.TempDir(), "devingress-public")
	ldflags := fmt.Sprintf("-X github.com/WonderPanda/devingress/internal/public.accessURL=%s/%%s "+
		"-X github.com/WonderPanda/devingress/internal/public.cloudflareAPI=%s", access.URL, api.URL)
	if out, err := exec.Command("go", "build", "-ldflags", ldflags, "-o", publicBin, "github.com/WonderPanda/devingress/cmd/devingress").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	in, listen := startPublic(t, publicBin, "example")
	var hits atomic.Int32 // requests the public routes' upstream saw
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		io.WriteString(w, hello)
	}))
	defer upstream.Close()
	_, upPort, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	deadPort, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	dir := checkout(t, in, "pub", fmt.Sprintf(`domain = %q

[[route]]
host = "web-${slug}"
to = %q
public = true

[[route]]
host = "raw-${slug}"
to = %[2]q
public = true
caddy = '''
header X-Raw-Body ran
reverse_proxy ${upstream}
'''

[[route]]
host = "dead-${slug}"
to = "%[3]d"
public = true

[[route]]
host = "private-${slug}"
to = %[2]q

[[route]]
host = "work-${slug}"
to = %[2]q
public = "work"

[[route]]
host = "me-${slug}"
to = %[2]q
public = "personal"
`, domain, upPort, deadPort))
	out := up(t, in, dir)
	if !strings.Contains(out, "  https://web-pub."+domain+" -> localhost:"+upPort+"  (public https://web-pub."+pubSuffix+")\n") {
		t.Errorf("up does not show the public URL:\n%s", out)
	}

	issuer := access.URL + "/example"
	now := time.Now()
	valid := jwt.Claims{Issuer: issuer, Audience: jwt.Audience{pubAUD}, Subject: "viewer",
		IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(time.Hour))}
	with := func(f func(*jwt.Claims)) jwt.Claims { c := valid; f(&c); return c }
	rogue, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	good := sign(t, key, valid)
	work := sign(t, key, with(func(c *jwt.Claims) { c.Audience = jwt.Audience{workAUD} }))
	personal := sign(t, key, with(func(c *jwt.Claims) { c.Audience = jwt.Audience{personalAUD} }))

	// The listener comes up with the reload; wait for the route to answer.
	if err := poll(30*time.Second, func() error {
		st, _, _, err := get(listen, "web-pub."+pubSuffix, good)
		if err == nil && st != http.StatusOK {
			err = fmt.Errorf("status %d", st)
		}
		return err
	}); err != nil {
		t.Fatalf("web-pub.%s never served with a valid token: %v\n%s", pubSuffix, err, in.log.String())
	}

	for _, c := range []struct {
		name, host, token string
		status            int
		body              string // the body contains it
	}{
		{"valid token", "web-pub." + pubSuffix, good, 200, hello},
		{"valid token, raw caddy body", "raw-pub." + pubSuffix, good, 200, hello},
		{"no token", "web-pub." + pubSuffix, "", 403, "needs a Cloudflare Access sign-in"},
		{"no token, raw caddy body", "raw-pub." + pubSuffix, "", 403, "needs a Cloudflare Access sign-in"},
		{"expired", "web-pub." + pubSuffix, sign(t, key, with(func(c *jwt.Claims) { c.Expiry = jwt.NewNumericDate(now.Add(-time.Minute)) })), 403, "sign-in"},
		{"wrong aud", "web-pub." + pubSuffix, sign(t, key, with(func(c *jwt.Claims) { c.Audience = jwt.Audience{"other-app"} })), 403, "sign-in"},
		{"wrong iss", "raw-pub." + pubSuffix, sign(t, key, with(func(c *jwt.Claims) { c.Issuer = access.URL + "/evil" })), 403, "sign-in"},
		{"bad signature", "raw-pub." + pubSuffix, sign(t, rogue, valid), 403, "sign-in"},
		{"unknown host", "nope." + pubSuffix, good, 404, "no public route is registered for nope." + pubSuffix},
		{"non-public route", "private-pub." + pubSuffix, good, 404, "no public route is registered"},
		{"stopped upstream", "dead-pub." + pubSuffix, good, 502, fmt.Sprintf("nothing answered at localhost:%d for dead-pub.%s", deadPort, pubSuffix)},
		// Each route lets in its own audience only.
		{"work token, work route", "work-pub." + pubSuffix, work, 200, hello},
		{"work token, personal route", "me-pub." + pubSuffix, work, 403, "sign-in"},
		{"personal token, personal route", "me-pub." + pubSuffix, personal, 200, hello},
		{"personal token, work route", "work-pub." + pubSuffix, personal, 403, "sign-in"},
		{"personal token, public = true route", "web-pub." + pubSuffix, personal, 403, "sign-in"},
		{"access_aud token, personal route", "me-pub." + pubSuffix, good, 403, "sign-in"},
		{"no token, personal route", "me-pub." + pubSuffix, "", 403, "needs a Cloudflare Access sign-in"},
	} {
		before := hits.Load()
		status, header, body, err := get(listen, c.host, c.token)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		t.Logf("%-36s %-28s %d", c.name, c.host, status)
		if status != c.status || !strings.Contains(body, c.body) {
			t.Errorf("%s: got %d %q, want %d with %q", c.name, status, body, c.status, c.body)
		}
		if status != 200 && status != 502 {
			if n := hits.Load() - before; n != 0 {
				t.Errorf("%s: the upstream saw %d requests", c.name, n)
			}
			if header.Get("X-Raw-Body") != "" {
				t.Errorf("%s: the raw caddy body ran before the Access check", c.name)
			}
			for _, other := range []string{"web-pub", "raw-pub", "dead-pub", "private-pub", "work-pub", "me-pub", dir} {
				if strings.Contains(body, other) && !strings.Contains(c.host, other) {
					t.Errorf("%s: body names %s: %q", c.name, other, body)
				}
			}
		}
		if c.name == "valid token, raw caddy body" && header.Get("X-Raw-Body") != "ran" {
			t.Errorf("%s: the raw caddy body did not run", c.name)
		}
	}

	// serve keeps a proxied CNAME to the tunnel for each public name, and deletes them on down.
	wantPOST := []string{"POST dead-pub.example.dev", "POST raw-pub.example.dev", "POST web-pub.example.dev", "POST work-pub.example.dev", "POST me-pub.example.dev"}
	if err := poll(30*time.Second, func() error { return api.has(wantPOST...) }); err != nil {
		t.Errorf("CNAMEs: %v\n%s", err, in.log.String())
	}
	if out, err := in.run(dir, "down"); err != nil {
		t.Fatalf("down: %v\n%s", err, out)
	}
	if err := poll(30*time.Second, func() error {
		return api.has("DELETE dead-pub.example.dev", "DELETE raw-pub.example.dev", "DELETE web-pub.example.dev", "DELETE work-pub.example.dev", "DELETE me-pub.example.dev")
	}); err != nil {
		t.Errorf("after down: %v\n%s", err, in.log.String())
	}
	if strings.Contains(in.log.String(), pubToken) {
		t.Errorf("serve's log quotes the token:\n%s", in.log.String())
	}
	if status, _, _, err := get(listen, "web-pub."+pubSuffix, good); err != nil || status != 404 {
		t.Errorf("after down: %d, %v; want 404", status, err)
	}

	// A route file whose domain is the suffix: the public name is also the local host, and both
	// serve, the local one over HTTPS with the local CA, the public one on the public listener.
	same := checkout(t, in, "same", fmt.Sprintf("domain = %q\n\n[[route]]\nhost = \"web-${slug}\"\nto = %q\npublic = true\n", pubSuffix, upPort))
	if out := up(t, in, same); !strings.Contains(out, "  https://web-same."+pubSuffix+" -> localhost:"+upPort+"  (public https://web-same."+pubSuffix+")\n") {
		t.Errorf("up:\n%s", out)
	}
	in.waitServes(t, pool(t, filepath.Join(caDir, "rootCA.pem")), "web-same."+pubSuffix)
	if status, _, body, err := get(listen, "web-same."+pubSuffix, good); err != nil || status != 200 || body != hello {
		t.Errorf("public site of a route whose domain is the suffix: %d %q, %v", status, body, err)
	}
	if status, _, _, err := get(listen, "web-same."+pubSuffix, ""); err != nil || status != 403 {
		t.Errorf("same, no token: %d, %v; want 403", status, err)
	}

	// Fail closed: a team whose key set does not answer, with nothing cached, lets nothing in.
	down, downListen := startPublic(t, publicBin, "down")
	ddir := checkout(t, down, "pubdown", fmt.Sprintf("domain = %q\n\n[[route]]\nhost = \"web-${slug}\"\nto = %q\npublic = true\n", domain, upPort))
	up(t, down, ddir)
	downToken := sign(t, key, with(func(c *jwt.Claims) { c.Issuer = access.URL + "/down" }))
	before := hits.Load()
	if err := poll(30*time.Second, func() error {
		status, _, body, err := get(downListen, "web-pubdown."+pubSuffix, downToken)
		if err == nil && (status != 403 || !strings.Contains(body, "sign-in")) {
			err = fmt.Errorf("got %d %q, want 403", status, body)
		}
		return err
	}); err != nil {
		t.Errorf("unreachable key set: %v", err)
	}
	if n := hits.Load() - before; n != 0 {
		t.Errorf("unreachable key set: the upstream saw %d requests", n)
	}
}

// startPublic runs a serve of binary with [public] for Access team on a free loopback port, and
// returns it and that listen address.
func startPublic(t *testing.T, binary, team string) (*instance, string) {
	t.Helper()
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	listen := fmt.Sprintf("127.0.0.1:%d", port)
	// Short root: the admin socket path must fit in 103 bytes on macOS.
	root, err := os.MkdirTemp("", "dp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	tokenFile := filepath.Join(root, "config", "devingress", "cloudflare-token")
	if err := os.MkdirAll(filepath.Dir(tokenFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte(pubToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := fmt.Sprintf("[public]\nsuffix = %q\ntoken_file = \"cloudflare-token\"\ntunnel_id = %q\naccess_team = %q\naccess_aud = [%q]\nlisten = %q\n"+
		"\n[public.audiences]\nwork = [%q]\npersonal = [%q]\n",
		pubSuffix, pubTunnel, team, pubAUD, listen, workAUD, personalAUD)
	in, err := startInstanceWith(binary, root, caDir, "", conf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.stop()
		if t.Failed() {
			t.Logf("--- serve log (%s) ---\n%s", team, in.log.String())
		}
	})
	return in, listen
}

// get sends what cloudflared would: GET / to the public listener with Host host, and the
// Access token in Cf-Access-Jwt-Assertion when token is set.
func get(listen, host, token string) (int, http.Header, string, error) {
	req, err := http.NewRequest(http.MethodGet, "http://"+listen+"/", nil)
	if err != nil {
		return 0, nil, "", err
	}
	req.Host = host
	if token != "" {
		req.Header.Set("Cf-Access-Jwt-Assertion", token)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body), err
}

func sign(t *testing.T, key *rsa.PrivateKey, c jwt.Claims) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "e2e-key"))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := jwt.Signed(signer).Claims(c).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// newAccessFake serves <team>/cdn-cgi/access/certs as Cloudflare Access does, holding key for
// team "example"; team "down" answers 503.
func newAccessFake(t *testing.T, key *rsa.PrivateKey) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/example/cdn-cgi/access/certs":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "e2e-key", Algorithm: "RS256", Use: "sig"}}})
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// dnsFake is the slice of Cloudflare's DNS API serve's reconcile uses, for one zone example.dev.
// It records "POST <name> <content> proxied=<bool>" and "DELETE <name> <content>".
type dnsFake struct {
	*httptest.Server
	mu      sync.Mutex
	records map[string][2]string // id -> name, content
	writes  []string
	next    int
}

func newDNSFake(t *testing.T) *dnsFake {
	f := &dnsFake{records: map[string][2]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+pubToken {
			t.Errorf("request without the token: %s %s", r.Method, r.URL)
		}
		reply := func(result any, n int) {
			json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{}, "result": result,
				"result_info": map[string]int{"page": 1, "per_page": 100, "count": n, "total_count": n}})
		}
		q, path := r.URL.Query(), strings.TrimPrefix(r.URL.Path, "/client/v4")
		switch {
		case r.Method == http.MethodGet && path == "/zones":
			reply([]map[string]string{{"id": "z1", "name": pubSuffix}}, 1)
		case r.Method == http.MethodGet && path == "/zones/z1/dns_records":
			recs := []map[string]any{}
			for id, rec := range f.records {
				if (q.Get("name") == "" || q.Get("name") == rec[0]) && (q.Get("content.exact") == "" || q.Get("content.exact") == rec[1]) {
					recs = append(recs, map[string]any{"id": id, "type": "CNAME", "name": rec[0], "content": rec[1], "proxied": true, "ttl": 1})
				}
			}
			reply(recs, len(recs))
		case r.Method == http.MethodPost && path == "/zones/z1/dns_records":
			var rec struct {
				Type, Name, Content string
				Proxied             bool
			}
			json.NewDecoder(r.Body).Decode(&rec)
			f.next++
			id, name := fmt.Sprint("r", f.next), rec.Name+"."+pubSuffix
			f.records[id] = [2]string{name, rec.Content}
			f.writes = append(f.writes, fmt.Sprintf("POST %s %s %s proxied=%v", name, rec.Type, rec.Content, rec.Proxied))
			reply(map[string]any{"id": id, "type": rec.Type, "name": name, "content": rec.Content, "proxied": rec.Proxied}, 1)
		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/zones/z1/dns_records/"):
			id := strings.TrimPrefix(path, "/zones/z1/dns_records/")
			f.writes = append(f.writes, "DELETE "+f.records[id][0]+" "+f.records[id][1])
			delete(f.records, id)
			reply(map[string]string{"id": id}, 1)
		default:
			t.Errorf("unexpected Cloudflare request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// has reports nil when, for each prefix, a write starts with it and, for a POST, creates a
// proxied CNAME to the tunnel.
func (f *dnsFake) has(prefixes ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range prefixes {
		want := p + " CNAME " + pubTunnel + ".cfargotunnel.com proxied=true"
		if strings.HasPrefix(p, "DELETE") {
			want = p + " " + pubTunnel + ".cfargotunnel.com"
		}
		if !slices.Contains(f.writes, want) {
			return fmt.Errorf("no write %q in %q", want, f.writes)
		}
	}
	return nil
}
