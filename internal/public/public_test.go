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
		{o, routefile.Site{Host: "web.example.dev"}, "example.dev", "", ""},                                                    // public unset
		{routefile.Owner{Domain: "example.dev", Remote: true}, routefile.Site{Host: "web.example.dev"}, "example.dev", "", ""}, // remote does not imply public
	} {
		name, skip := Name(c.o, c.s, c.suffix)
		if name != c.name || (c.skip == "") != (skip == "") || !strings.Contains(skip, c.skip) {
			t.Errorf("case %d: Name(%s) = %q, %q; want %q, %q", i, c.s.Host, name, skip, c.name, c.skip)
		}
	}
}

func TestNames(t *testing.T) {
	owners := []routefile.Owner{
		{Domain: "example.dev", Sites: []routefile.Site{{Host: "web.example.dev", Public: true}, {Host: "api.example.dev"}}},
		{Domain: "example.dev", Sites: []routefile.Site{{Host: "a.b.example.dev", Public: true}, {Host: "docs.example.dev", Public: true}}},
	}
	if got := Names(owners, "example.dev"); !slices.Equal(got, []string{"web.example.dev", "docs.example.dev"}) {
		t.Errorf("Names = %q", got)
	}
}
