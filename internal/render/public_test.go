package render

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/WonderPanda/devingress/internal/public"
	"github.com/WonderPanda/devingress/internal/routefile"
)

// httpServer is the part of an adapted http server the public tests read.
type httpServer struct {
	Listen []string `json:"listen"`
	Routes []struct {
		Match []struct {
			Host []string `json:"host"`
		} `json:"match"`
		Handle []struct {
			Handler string `json:"handler"`
			Routes  []struct {
				Match  json.RawMessage `json:"match"`
				Handle []struct {
					Handler string   `json:"handler"`
					Team    string   `json:"team"`
					AUD     []string `json:"aud"`
				} `json:"handle"`
			} `json:"routes"`
		} `json:"handle"`
	} `json:"routes"`
}

func adaptServers(t *testing.T, o Options, owners []routefile.Owner) map[string]httpServer {
	t.Helper()
	o.CARoot, o.StorageDir = "", t.TempDir() // no mkcert root on the test machine
	text, err := Caddyfile(o, owners)
	if err != nil {
		t.Fatal(err)
	}
	cfgJSON, err := Adapt(text)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	var cfg struct {
		Apps struct {
			HTTP struct {
				Servers map[string]httpServer `json:"servers"`
			} `json:"http"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(cfgJSON, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg.Apps.HTTP.Servers
}

// Every public site is served by one server that listens on the public listen address alone,
// and its first handler, ahead of everything a raw caddy body adds (named matchers, handle
// blocks, headers), is the Access check with the configured team and audiences.
func TestPublicAccessRunsFirst(t *testing.T) {
	owners := publicOwners(t)
	owners = append(owners, routefile.Owner{Dir: "/src/raw", Domain: "example.dev", Sites: []routefile.Site{{
		Host: "raw.example.dev", Upstream: "localhost:4002", Public: true,
		Caddy: "@ws path /ws\nhandle @ws {\n\treverse_proxy localhost:4002\n}\nheader X-Frame-Options DENY\nrespond \"raw body\" 200\n",
	}}})
	var pub *httpServer
	for _, s := range adaptServers(t, publicOptions(), owners) {
		if slices.Contains(s.Listen, "127.0.0.1:8480") {
			if !slices.Equal(s.Listen, []string{"127.0.0.1:8480"}) {
				t.Errorf("public server listens on %q, want 127.0.0.1:8480 only", s.Listen)
			}
			pub = &s
		}
	}
	if pub == nil {
		t.Fatal("no server listens on 127.0.0.1:8480")
	}
	var hosts []string
	for _, r := range pub.Routes {
		if len(r.Match) == 0 {
			continue // the catch-all 404
		}
		host := r.Match[0].Host[0]
		hosts = append(hosts, host)
		first := r.Handle[0].Routes[0]
		if r.Handle[0].Handler != "subroute" || len(first.Match) != 0 || first.Handle[0].Handler != public.Directive {
			t.Errorf("%s: first handler is not an unconditional %s: %+v", host, public.Directive, r.Handle)
			continue
		}
		if h := first.Handle[0]; h.Team != "example" || !slices.Equal(h.AUD, []string{"aud-tag-1", "aud-tag-2"}) {
			t.Errorf("%s: access check %+v", host, h)
		}
	}
	slices.Sort(hosts)
	if want := []string{"raw.example.dev", "realtime-my-branch.example.dev", "web-my-branch.example.dev"}; !slices.Equal(hosts, want) {
		t.Errorf("public hosts = %q, want %q (api is not public, a.b needs two labels)", hosts, want)
	}
}

// Two owners claiming one public name fail, naming both. A public name equal to a local host,
// its own or another owner's, is no conflict: the public site is on its own listener.
func TestPublicNameConflicts(t *testing.T) {
	o := publicOptions()
	web := func(dir, domain string) routefile.Owner {
		return routefile.Owner{Dir: dir, Domain: domain, Sites: []routefile.Site{{Host: "web." + domain, Upstream: "localhost:3000", Public: true}}}
	}
	_, err := Caddyfile(o, []routefile.Owner{web("/src/a", "example.dev"), web("/src/b", "test")})
	if err == nil || !strings.Contains(err.Error(), "public name web.example.dev is claimed by both /src/a and /src/b") {
		t.Errorf("err = %v, want a conflict naming both owners", err)
	}
	local := routefile.Owner{Dir: "/src/c", Domain: "example.dev", Sites: []routefile.Site{{Host: "web.example.dev", Upstream: "localhost:3001"}}}
	if _, err := Caddyfile(o, []routefile.Owner{local, web("/src/b", "test")}); err != nil {
		t.Errorf("public name equal to another owner's local host: %v", err)
	}
	if _, err := Caddyfile(o, []routefile.Owner{web("/src/a", "example.dev")}); err != nil {
		t.Errorf("public name equal to its own local host: %v", err)
	}
	// Without [public], public = true claims nothing.
	if _, err := Caddyfile(goldenOptions(), []routefile.Owner{web("/src/a", "example.dev"), web("/src/b", "test")}); err != nil {
		t.Errorf("without [public]: %v", err)
	}
}

// Without [public], public = true changes nothing: the golden route file marks web and realtime
// public, and local.Caddyfile and remote.Caddyfile are what they were before public mode.
func TestPublicOffRendersNothing(t *testing.T) {
	owners := goldenOwners(t)
	if !owners[0].Sites[0].Public {
		t.Fatal("testdata/routes.toml no longer marks web public")
	}
	text, err := Caddyfile(goldenOptions(), owners)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, public.Directive) || strings.Contains(text, "http://web-") {
		t.Errorf("public site rendered without [public]:\n%s", text)
	}
}

// The adapted config gives each public site an Access check for its own audience, and none to a
// site whose audience config.toml does not define.
func TestPublicAudiencesAdapt(t *testing.T) {
	aud := map[string][]string{}
	for _, s := range adaptServers(t, audienceOptions(), audienceOwners(t)) {
		if !slices.Contains(s.Listen, "127.0.0.1:8480") {
			continue
		}
		for _, r := range s.Routes {
			if len(r.Match) > 0 {
				aud[r.Match[0].Host[0]] = r.Handle[0].Routes[0].Handle[0].AUD
			}
		}
	}
	want := map[string][]string{
		"web-my-branch.example.dev": {"aud-tag-1", "aud-tag-2"},
		"me-my-branch.example.dev":  {"aud-tag-3"},
	}
	if !maps.EqualFunc(aud, want, slices.Equal) {
		t.Errorf("public sites' AUD = %q, want %q", aud, want)
	}
}
