package public

import (
	"slices"
	"strings"
	"testing"

	"github.com/WonderPanda/devingress/internal/routefile"
)

func TestName(t *testing.T) {
	o := routefile.Owner{Dir: "/a", Domain: "example.dev"}
	pub := func(host string) routefile.Site { return routefile.Site{Host: host, Public: true} }
	named := func(host, audience string) routefile.Site {
		return routefile.Site{Host: host, Public: true, Audience: audience}
	}
	for i, c := range []struct {
		o          routefile.Owner
		s          routefile.Site
		suffix     string
		name, skip string
	}{
		{o, pub("web-my-branch.example.dev"), "example.dev", "web-my-branch.example.dev", ""},
		{routefile.Owner{Domain: "test"}, pub("web-my-branch.test"), "example.dev", "web-my-branch.example.dev", ""},
		{o, pub("a.b.example.dev"), "example.dev", "", `"a.b" is 2 DNS labels, and Cloudflare's Universal SSL certificate covers one label under example.dev`},
		{o, pub(strings.Repeat("x", 64) + ".example.dev"), "example.dev", "", "is 64 characters"},
		{o, pub("-web.example.dev"), "example.dev", "", "is not a DNS label"},
		{routefile.Owner{}, pub("web"), "example.dev", "", "the route file sets no domain"},
		{o, pub("web.example.dev"), "", "", "config.toml has no [public] section"},
		{o, named("me.example.dev", "personal"), "example.dev", "me.example.dev", ""},
		{o, named("me.example.dev", "removed"), "example.dev", "", `audience "removed" is not defined in config.toml's [public.audiences]`},
		{o, named("me.example.dev", "removed"), "", "", "config.toml has no [public] section"},                                 // without [public], nothing to check against
		{o, routefile.Site{Host: "web.example.dev"}, "example.dev", "", ""},                                                    // public unset
		{routefile.Owner{Domain: "example.dev", Remote: true}, routefile.Site{Host: "web.example.dev"}, "example.dev", "", ""}, // remote does not imply public
	} {
		name, skip := Name(c.o, c.s, c.suffix, map[string][]string{"personal": {"aud-tag-2"}})
		if name != c.name || (c.skip == "") != (skip == "") || !strings.Contains(skip, c.skip) {
			t.Errorf("case %d: Name(%s) = %q, %q; want %q, %q", i, c.s.Host, name, skip, c.name, c.skip)
		}
	}
}

func TestNames(t *testing.T) {
	owners := []routefile.Owner{
		{Domain: "example.dev", Sites: []routefile.Site{{Host: "web.example.dev", Public: true}, {Host: "api.example.dev"}}},
		{Domain: "example.dev", Sites: []routefile.Site{{Host: "a.b.example.dev", Public: true}, {Host: "docs.example.dev", Public: true}}},
		{Domain: "example.dev", Sites: []routefile.Site{
			{Host: "me.example.dev", Public: true, Audience: "personal"},
			{Host: "old.example.dev", Public: true, Audience: "removed"}, // no CNAME for an undefined audience
		}},
	}
	got := Names(owners, "example.dev", map[string][]string{"personal": {"aud-tag-2"}})
	if !slices.Equal(got, []string{"web.example.dev", "docs.example.dev", "me.example.dev"}) {
		t.Errorf("Names = %q", got)
	}
}

func TestAUD(t *testing.T) {
	def, audiences := []string{"aud-tag-1"}, map[string][]string{"personal": {"aud-tag-2", "aud-tag-3"}}
	for _, c := range []struct {
		audience string
		aud      []string
		ok       bool
	}{
		{"", def, true},
		{"personal", audiences["personal"], true},
		{"removed", nil, false},
	} {
		aud, ok := AUD(routefile.Site{Public: true, Audience: c.audience}, def, audiences)
		if !slices.Equal(aud, c.aud) || ok != c.ok {
			t.Errorf("AUD(%q) = %q, %v; want %q, %v", c.audience, aud, ok, c.aud, c.ok)
		}
	}
}
