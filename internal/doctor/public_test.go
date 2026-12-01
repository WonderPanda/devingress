package doctor

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/WonderPanda/devingress/internal/config"
	"github.com/WonderPanda/devingress/internal/routefile"
	"github.com/WonderPanda/devingress/internal/state"
)

// cfIP is an address in Cloudflare's proxy range; docIP is a documentation address outside it.
var (
	cfIP  = net.ParseIP("104.16.1.1")
	cfIP6 = net.ParseIP("2606:4700::6810:101")
	docIP = net.ParseIP("203.0.113.5")
)

// answer is an HTTPDo that records the URL it was asked for and answers status with header
// and body, or fails with err.
func answer(asked *[]string, status int, header http.Header, body string, err error) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		if asked != nil {
			*asked = append(*asked, req.URL.String())
		}
		if err != nil {
			return nil, err
		}
		if header == nil {
			header = http.Header{}
		}
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

const jwks = `{"keys":[{"kty":"RSA","kid":"k1","alg":"RS256","use":"sig","n":"0vx7agoebGcQSuuPiLJXZptN9nndrQmbXEps2aiAFbWhM78LhWx4cbbfAAtVT86zwu1RK7aPFFxuhDR1L6tSoc_BJECPebWKRXjBZCiFV4n3oknjhMstn64tZ_2W-5JsGY4Hc5n9yBXArwl93lqt7_RN5w6Cf0h4QyQ5v-65YGjQR0_FDW2QvzqY368QQMicAtaSqzs8KJZgnYb9c7d0zgdAZHzu6qMQvRL5hajrn1n91CbOpbISD08qNLyrdkt-bFTWhAI4vMQFh6WeZu0fM4lFd2NcRwr3XPksINHaQ-G_xBniIqbw0Ls1jF44-csFCur-kEgU8awapJzKnqDKgw","e":"AQAB"}],"public_cert":{"kid":"k1","cert":"-"}}`

func TestCheckAccessKeys(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(*http.Request) (*http.Response, error)
		want Status
		msg  string
	}{
		{"keys", answer(nil, 200, nil, jwks, nil), OK, "holds 1 keys"},
		{"no keys", answer(nil, 200, nil, `{"keys":[]}`, nil), Fail, "holds no key"},
		{"404", answer(nil, 404, nil, "", nil), Fail, "answered Not Found"},
		{"unreachable", answer(nil, 0, nil, "", errors.New("no such host")), Fail, "no such host"},
		{"not json", answer(nil, 200, nil, "<html>", nil), Fail, "invalid character"},
	} {
		got := checkAccessKeys(Deps{HTTPDo: c.do}, "example")
		if got.Status != c.want || !strings.Contains(got.Message, c.msg) || got.Subject != "https://example.cloudflareaccess.com/cdn-cgi/access/certs" {
			t.Errorf("%s: %+v, want %s with %q", c.name, got, c.want, c.msg)
		}
		if got.Status == Fail && (!strings.Contains(got.Message, "every public request gets 403") || !strings.Contains(got.Fix, "access_team")) {
			t.Errorf("%s: %+v, want the 403 consequence and an access_team fix", c.name, got)
		}
	}
}

func TestCheckApex(t *testing.T) {
	ns := func(names []*net.NS, err error) Deps {
		return Deps{LookupNS: func(string) ([]*net.NS, error) { return names, err }}
	}
	for _, c := range []struct {
		name string
		deps Deps
		want Status
		msg  string
	}{
		{"apex", ns([]*net.NS{{Host: "ns1.example.net."}}, nil), OK, "is a zone apex"},
		{"below apex", ns(nil, &net.DNSError{Err: "no such host", Name: "pub.example.dev", IsNotFound: true}), Warn, "Advanced Certificate Manager"},
		{"lookup fails", ns(nil, &net.DNSError{Err: "i/o timeout", IsTimeout: true}), Warn, "cannot look up its NS records"},
	} {
		got := checkApex(c.deps, "example.dev", nil)
		if got.Status != c.want || !strings.Contains(got.Message, c.msg) || (got.Status != OK && got.Fix == "") {
			t.Errorf("%s: %+v, want %s with %q and a fix", c.name, got, c.want, c.msg)
		}
	}
}

// A suffix that "devingress dns setup" routes to serve's DNS listener is not asked: the answer
// would come from serve, not public DNS.
func TestCheckApexRoutedLocally(t *testing.T) {
	deps := Deps{LookupNS: func(string) ([]*net.NS, error) { t.Error("asked for NS records"); return nil, nil }}
	got := checkApex(deps, "example.dev", map[string]string{"example.dev": "/etc/resolver/example.dev"})
	if got.Status != Warn || !strings.Contains(got.Message, "/etc/resolver/example.dev routes example.dev to serve's DNS listener") {
		t.Errorf("%+v", got)
	}
}

func TestCheckPublicDNS(t *testing.T) {
	lookup := func(ips []net.IP, err error) Deps {
		return Deps{Lookup: func(string) ([]net.IP, error) { return ips, err }}
	}
	routed := map[string]string{"example.dev": "/etc/systemd/resolved.conf.d/devingress-example.dev.conf"}
	for _, c := range []struct {
		name   string
		deps   Deps
		routed map[string]string
		want   Status
		msg    string
	}{
		{"cloudflare v4", lookup([]net.IP{cfIP}, nil), nil, OK, "resolves to Cloudflare"},
		{"cloudflare v6", lookup([]net.IP{cfIP6}, nil), nil, OK, "resolves to Cloudflare"},
		{"elsewhere", lookup([]net.IP{docIP}, nil), nil, Fail, "not Cloudflare's proxy"},
		{"nxdomain", lookup(nil, errors.New("no such host")), nil, Fail, "does not resolve"},
		{"loopback, routed here", lookup([]net.IP{net.ParseIP("127.0.0.1")}, nil), routed, Warn, "routes example.dev to serve's DNS listener"},
		{"loopback, not routed", lookup([]net.IP{net.ParseIP("127.0.0.1")}, nil), nil, Fail, "not Cloudflare's proxy"},
	} {
		got := checkPublicDNS(c.deps, "web.example.dev", c.routed)
		if got.Status != c.want || !strings.Contains(got.Message, c.msg) || (got.Status != OK && got.Fix == "") {
			t.Errorf("%s: %+v, want %s with %q and a fix", c.name, got, c.want, c.msg)
		}
	}
}

func TestCheckSignIn(t *testing.T) {
	loc := func(u string) http.Header { return http.Header{"Location": {u}} }
	for _, c := range []struct {
		name string
		do   func(*http.Request) (*http.Response, error)
		want Status
		msg  string
	}{
		{"access login", answer(nil, 302, loc("https://example.cloudflareaccess.com/cdn-cgi/access/login/web.example.dev?redirect_url=%2F"), "", nil), OK, "redirects to example.cloudflareaccess.com"},
		{"403", answer(nil, 403, nil, "", nil), OK, "answers 403"},
		{"open", answer(nil, 200, nil, "<html>app</html>", nil), Fail, "answers OK without sign-in"},
		{"other team", answer(nil, 302, loc("https://evil.cloudflareaccess.com/login"), "", nil), Fail, "not to example.cloudflareaccess.com"},
		{"app redirect", answer(nil, 301, loc("/login"), "", nil), Fail, "redirecting to \"/login\""},
		{"tunnel down", answer(nil, 0, nil, "", errors.New("EOF")), Fail, "request failed"},
	} {
		var asked []string
		do := c.do
		got := checkSignIn(Deps{HTTPNoRedirect: func(r *http.Request) (*http.Response, error) {
			asked = append(asked, r.URL.String()+" cookies="+r.Header.Get("Cookie"))
			return do(r)
		}}, "web.example.dev", "example", "")
		if got.Status != c.want || !strings.Contains(got.Message, c.msg) || (got.Status != OK && got.Fix == "") {
			t.Errorf("%s: %+v, want %s with %q and a fix", c.name, got, c.want, c.msg)
		}
		if !slices.Equal(asked, []string{"https://web.example.dev/ cookies="}) {
			t.Errorf("%s: asked %q", c.name, asked)
		}
	}
}

// The sign-in fix names the config.toml key the site's AUD tag goes in.
func TestCheckSignInFixNamesAudience(t *testing.T) {
	open := Deps{HTTPNoRedirect: answer(nil, 200, nil, "", nil)}
	if got := checkSignIn(open, "web.example.dev", "example", ""); !strings.Contains(got.Fix, "*.example.dev") || !strings.HasSuffix(got.Fix, "to access_aud") {
		t.Errorf("default audience: %+v", got)
	}
	if got := checkSignIn(open, "me.example.dev", "example", "personal"); !strings.Contains(got.Fix, "application for me.example.dev") ||
		!strings.HasSuffix(got.Fix, "to personal under [public.audiences]") {
		t.Errorf("named audience: %+v", got)
	}
}

func TestCheckCloudflared(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(*http.Request) (*http.Response, error)
		want Status
		msg  string
	}{
		{"ready", answer(nil, 200, nil, `{"status":200,"readyConnections":4}`, nil), OK, "the tunnel is connected"},
		{"not ready", answer(nil, 503, nil, `{"status":503,"readyConnections":0}`, nil), Fail, "no connection to Cloudflare"},
		{"not running", answer(nil, 0, nil, "", errors.New("connection refused")), Fail, "cloudflared does not answer"},
	} {
		var asked []string
		do := c.do
		got := checkCloudflared(Deps{HTTPDo: func(r *http.Request) (*http.Response, error) { asked = append(asked, r.URL.String()); return do(r) }}, "127.0.0.1:20241")
		if got.Status != c.want || !strings.Contains(got.Message, c.msg) || (got.Status != OK && got.Fix == "") {
			t.Errorf("%s: %+v, want %s with %q and a fix", c.name, got, c.want, c.msg)
		}
		if !slices.Equal(asked, []string{"http://127.0.0.1:20241/ready"}) {
			t.Errorf("%s: asked %q", c.name, asked)
		}
	}
}

func TestCheckPublicListener(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	dial := Deps{Dial: net.DialTimeout}
	if got := checkPublicListener(dial, l.Addr().String()); got.Status != OK {
		t.Errorf("listening: %+v", got)
	}
	l.Close()
	if got := checkPublicListener(dial, l.Addr().String()); got.Status != Fail || !strings.Contains(got.Fix, "restart serve") {
		t.Errorf("closed: %+v", got)
	}
}

// Run with [public]: every public check appears, the sign-in check runs only for a name that
// resolves to Cloudflare, a public = true host without a public name is warned about, and
// cloudflared is asked when cloudflared_metrics is set. No output quotes the token.
func TestRunPublic(t *testing.T) {
	root := isolate(t)
	t.Setenv("CAROOT", t.TempDir())
	confDir := filepath.Join(root, "xdg_config_home", "devingress")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "cloudflare-token"), []byte(fakeToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := `https_port = 18443
dns_listen = ""
[public]
suffix = "example.dev"
token_file = "cloudflare-token"
tunnel_id = "6ff42ae2-765d-4adf-8112-31c55c1551ef"
access_team = "example"
access_aud = ["aud-tag-1"]
cloudflared_metrics = "127.0.0.1:20241"

[public.audiences]
personal = ["aud-tag-2", "aud-tag-3"]
spare = ["aud-tag-4"]
`
	if err := os.WriteFile(filepath.Join(confDir, "config.toml"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	saveOwner := func(o routefile.Owner) {
		if err := state.New(config.StateDir()).Save(o); err != nil {
			t.Fatal(err)
		}
	}
	saveOwner(routefile.Owner{Dir: dir, File: "devingress.toml", Slug: "x", Domain: "test", Sites: []routefile.Site{
		{Host: "web.test", Upstream: "localhost:3000", Public: true},
		{Host: "new.test", Upstream: "localhost:3001", Public: true},
		{Host: "a.b.test", Upstream: "localhost:3002", Public: true},
		{Host: "me.test", Upstream: "localhost:3003", Public: true, Audience: "personal"},
		{Host: "gone.test", Upstream: "localhost:3004", Public: true, Audience: "removed"},
	}})

	var asked []string
	deps := Deps{
		GOOS:       "linux",
		Dial:       func(string, string, time.Duration) (net.Conn, error) { return nil, errors.New("refused") },
		DialTLS:    func(string, string, *tls.Config) (*tls.Conn, error) { return nil, errors.New("refused") },
		CertPool:   func() (*x509.CertPool, error) { return x509.NewCertPool(), nil },
		Interfaces: func() ([]Iface, error) { return nil, nil },
		ReadFile:   os.ReadFile,
		Glob:       func(string) ([]string, error) { return nil, nil },
		Executable: func() (string, error) { return "/usr/local/bin/devingress", nil },
		Exchange:   func(*dns.Msg, string) (*dns.Msg, error) { return nil, errors.New("refused") },
		Lookup: func(host string) ([]net.IP, error) {
			if host == "web.example.dev" {
				return []net.IP{cfIP}, nil
			}
			return nil, errors.New("no such host")
		},
		LookupNS: func(string) ([]*net.NS, error) { return []*net.NS{{Host: "ns1.example.net."}}, nil },
		HTTPDo: func(r *http.Request) (*http.Response, error) {
			asked = append(asked, r.URL.String())
			if strings.HasSuffix(r.URL.Path, "/certs") {
				return answer(nil, 200, nil, jwks, nil)(r)
			}
			return answer(nil, 200, nil, "", nil)(r)
		},
		HTTPNoRedirect: func(r *http.Request) (*http.Response, error) {
			asked = append(asked, r.URL.String())
			return answer(nil, 302, http.Header{"Location": {"https://example.cloudflareaccess.com/cdn-cgi/access/login/web.example.dev"}}, "", nil)(r)
		},
	}
	checks := Run(deps)
	var got []string
	for _, c := range checks {
		got = append(got, string(c.Status)+" "+c.Check+" "+c.Subject)
		switch c.Subject {
		case "access_aud (default Access audience)", "personal (Access audience)", "spare (Access audience)", "gone.test":
			got = append(got, c.Subject+": "+c.Message+" | "+c.Fix)
		}
	}
	for _, want := range []string{
		"fail public 127.0.0.1:8480 (public listen)",
		"ok access https://example.cloudflareaccess.com/cdn-cgi/access/certs",
		"ok public example.dev (public suffix)",
		"ok access access_aud (default Access audience)",
		"access_aud (default Access audience): access_aud holds 1 AUD tag(s); used by web.example.dev, new.example.dev | ",
		"ok access personal (Access audience)",
		"personal (Access audience): audiences.personal holds 2 AUD tag(s); used by me.example.dev | ",
		"ok access spare (Access audience)",
		"spare (Access audience): audiences.spare holds 1 AUD tag(s); no public route uses it | ",
		"fail public gone.test",
		`gone.test: no public URL: audience "removed" is not defined in config.toml's [public.audiences] | ` +
			"define it under [public.audiences] in config.toml, or change the route's public value in devingress.toml of " + dir,
		"ok public web.example.dev (public DNS)",
		"ok public https://web.example.dev",
		"fail public new.example.dev (public DNS)",
		"warn public a.b.test",
		"ok cloudflared http://127.0.0.1:20241/ready",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("no check %q in:\n%s", want, strings.Join(got, "\n"))
		}
	}
	if slices.Contains(got, "ok public https://new.example.dev") || slices.Contains(got, "fail public https://new.example.dev") {
		t.Errorf("sign-in checked for a name that does not resolve:\n%s", strings.Join(got, "\n"))
	}
	if want := []string{"https://example.cloudflareaccess.com/cdn-cgi/access/certs", "https://web.example.dev/", "http://127.0.0.1:20241/ready"}; !slices.Equal(asked, want) {
		t.Errorf("HTTP requests = %q, want %q", asked, want)
	}
	out, err := json.Marshal(checks)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), fakeToken) {
		t.Fatalf("doctor output quotes the token:\n%s", out)
	}
}
