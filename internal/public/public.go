// Package public is devingress's public mode: the public names of the routes a route file marks
// public (true, or the name of an Access audience), the Caddy handler that lets a request through only with a valid Cloudflare
// Access token, and the CNAME records serve keeps pointing those names at the machine's
// Cloudflare Tunnel.
package public

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/WonderPanda/devingress/internal/routefile"
)

// accessURL is the Cloudflare Access team domain, with %s for the team name: the issuer of its
// tokens and the host of its key set. The e2e tests point it at a local fake with
// -ldflags -X; nothing else changes it.
var accessURL = "https://%s.cloudflareaccess.com"

// TeamURL is the Access team domain of team, the iss of every token it signs.
func TeamURL(team string) string { return fmt.Sprintf(accessURL, team) }

// CertsURL is where team publishes the keys its tokens are signed with.
func CertsURL(team string) string { return TeamURL(team) + "/cdn-cgi/access/certs" }

// labelRe is one DNS label: letters, digits and inner hyphens.
var labelRe = regexp.MustCompile(`(?i)^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// AUD is the Access audience site s is served to: def (config.toml's access_aud) when its route
// says public = true, or the AUD tags of the audience it names in audiences ([public.audiences]).
// ok is false when audiences does not define that name.
func AUD(s routefile.Site, def []string, audiences map[string][]string) (aud []string, ok bool) {
	if s.Audience == "" {
		return def, true
	}
	aud, ok = audiences[s.Audience]
	return aud, ok
}

// Name returns the public name of site s of o under suffix: s.Host with ".<domain>" replaced by
// ".<suffix>". name and skip are both "" when s is not marked public. Otherwise, when s gets no
// public name, skip says why. audiences is config.toml's [public.audiences]: a site naming an
// audience it does not define gets no public name.
func Name(o routefile.Owner, s routefile.Site, suffix string, audiences map[string][]string) (name, skip string) {
	if !s.Public {
		return "", ""
	}
	if suffix == "" {
		return "", "config.toml has no [public] section"
	}
	if _, ok := AUD(s, nil, audiences); !ok {
		return "", fmt.Sprintf("audience %q is not defined in config.toml's [public.audiences]", s.Audience)
	}
	if o.Domain == "" {
		return "", "the route file sets no domain, so there is no part of the host to replace with the suffix"
	}
	label, ok := strings.CutSuffix(s.Host, "."+o.Domain)
	switch {
	case !ok:
		return "", fmt.Sprintf("the host is not under the route file's domain %s", o.Domain)
	case strings.Contains(label, "."):
		return "", fmt.Sprintf("%q is %d DNS labels, and Cloudflare's Universal SSL certificate covers one label under %s",
			label, strings.Count(label, ".")+1, suffix)
	case len(label) > 63:
		return "", fmt.Sprintf("%q is %d characters, and a DNS label holds at most 63", label, len(label))
	case !labelRe.MatchString(label):
		return "", fmt.Sprintf("%q is not a DNS label (letters, digits and inner hyphens)", label)
	}
	return label + "." + suffix, ""
}

// Names lists the public names of every public site of owners, under suffix.
func Names(owners []routefile.Owner, suffix string, audiences map[string][]string) []string {
	var out []string
	for _, o := range owners {
		for _, s := range o.Sites {
			if n, _ := Name(o, s, suffix, audiences); n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}
