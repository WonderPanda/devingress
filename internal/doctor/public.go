package doctor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/WonderPanda/devingress/internal/config"
	"github.com/WonderPanda/devingress/internal/public"
	"github.com/WonderPanda/devingress/internal/routefile"
)

// cloudflareRanges are the addresses Cloudflare's proxy answers from, as published at
// https://www.cloudflare.com/ips/. A proxied record resolves to one of them.
var cloudflareRanges = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18",
		"108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17",
		"162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
		"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32",
		"2a06:98c0::/29", "2c0f:f248::/32",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

func isCloudflare(ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	return ok && slices.ContainsFunc(cloudflareRanges, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) })
}

// checkPublic is every public-mode check: the public listener, the Access key set, the suffix
// being a zone apex, one line per Access audience, then per public name its DNS and that it asks
// for sign-in, cloudflared's readiness when cloudflared_metrics is set, and the public hosts that
// get no public name.
func checkPublic(deps Deps, cfg config.Config, owners []routefile.Owner) []Check {
	p := cfg.Public
	routed := routedDomains(deps)
	out := []Check{checkPublicListener(deps, p.Listen), checkAccessKeys(deps, p.AccessTeam), checkApex(deps, p.Suffix, routed)}
	var sites []Check
	users := map[string][]string{} // audience ("" for access_aud) -> the public names it lets in
	for _, o := range owners {
		if _, err := os.Stat(o.Dir); err != nil {
			continue // covered by the owners check
		}
		for _, s := range o.Sites {
			name, skip := public.Name(o, s, p.Suffix, p.Audiences)
			if _, ok := public.AUD(s, nil, p.Audiences); s.Public && !ok {
				sites = append(sites, Check{Check: "public", Subject: s.Host, Status: Fail, Message: "no public URL: " + skip,
					Fix: "define it under [public.audiences] in config.toml, or change the route's public value in " + o.File + " of " + o.Label()})
			} else if skip != "" {
				sites = append(sites, Check{Check: "public", Subject: s.Host, Status: Warn, Message: "no public URL: " + skip,
					Fix: "in " + o.File + " of " + o.Label() + ", set domain and give the route a one-label host (e.g. web-${slug}), then devingress up"})
			}
			if name == "" {
				continue
			}
			users[s.Audience] = append(users[s.Audience], name)
			dns := checkPublicDNS(deps, name, routed)
			sites = append(sites, dns)
			if dns.Status == OK {
				sites = append(sites, checkSignIn(deps, name, p.AccessTeam, s.Audience))
			}
		}
	}
	out = append(out, checkAudience("access_aud", "access_aud (default Access audience)", p.AccessAUD, users[""]))
	for _, a := range slices.Sorted(maps.Keys(p.Audiences)) {
		out = append(out, checkAudience("audiences."+a, a+" (Access audience)", p.Audiences[a], users[a]))
	}
	out = append(out, sites...)
	if p.CloudflaredMetrics != "" {
		out = append(out, checkCloudflared(deps, p.CloudflaredMetrics))
	}
	return out
}

// checkPublicListener checks that serve's public listener, which cloudflared forwards to, accepts
// TCP: it opens only when serve started with [public] in config.toml.
func checkPublicListener(deps Deps, listen string) Check {
	subject := listen + " (public listen)"
	c, err := deps.Dial("tcp", listen, 2*time.Second)
	if err != nil {
		return Check{Check: "public", Subject: subject, Status: Fail, Message: "no listener accepts TCP on " + listen,
			Fix: "restart serve so it reads [public], and free " + listen + " if something else is using it"}
	}
	c.Close()
	return Check{Check: "public", Subject: subject, Status: OK, Message: "accepts TCP"}
}

// checkAccessKeys fetches the Access key set serve verifies tokens with. Without it, every
// public request gets 403.
func checkAccessKeys(deps Deps, team string) Check {
	certs := public.CertsURL(team)
	keys, err := public.FetchKeys(context.Background(), deps.HTTPDo, certs)
	if err != nil {
		return Check{Check: "access", Subject: certs, Status: Fail,
			Message: err.Error() + "; until serve can fetch it, every public request gets 403",
			Fix:     "set access_team in config.toml to your Zero Trust team name, the <team> of <team>.cloudflareaccess.com"}
	}
	return Check{Check: "access", Subject: certs, Status: OK, Message: fmt.Sprintf("Access key set holds %d keys", len(keys.Keys))}
}

// checkApex warns when the suffix is not a zone apex (it has no NS records): Cloudflare's
// Universal SSL certificate covers the apex and its first-level names only, so
// <label>.<suffix> would need Advanced Certificate Manager.
func checkApex(deps Deps, suffix string, routed map[string]string) Check {
	subject := suffix + " (public suffix)"
	for d := suffix; d != ""; {
		if p, ok := routed[d]; ok {
			return Check{Check: "public", Subject: subject, Status: Warn,
				Message: fmt.Sprintf("not checked: %s routes %s to serve's DNS listener, so this machine cannot see its public NS records", p, d),
				Fix:     "from another network: dig NS " + suffix + " (want Cloudflare's name servers)"}
		}
		_, d, _ = strings.Cut(d, ".")
	}
	ns, err := deps.LookupNS(suffix)
	var dnsErr *net.DNSError
	switch {
	case err == nil && len(ns) > 0:
		return Check{Check: "public", Subject: subject, Status: OK, Message: "is a zone apex"}
	case err != nil && !(errors.As(err, &dnsErr) && dnsErr.IsNotFound):
		return Check{Check: "public", Subject: subject, Status: Warn, Message: "cannot look up its NS records: " + err.Error(),
			Fix: "check that " + suffix + " is a Cloudflare zone (dig NS " + suffix + ")"}
	}
	return Check{Check: "public", Subject: subject, Status: Warn,
		Message: "has no NS records, so it is not a zone apex: Cloudflare's Universal SSL certificate covers a zone and " +
			"its first-level names, so <label>." + suffix + " needs Advanced Certificate Manager",
		Fix: "set suffix in [public] to the Cloudflare zone itself, the name its NS records are on (dig NS <name>)"}
}

// checkPublicDNS checks that name resolves to Cloudflare's proxy, as the proxied CNAME serve keeps
// makes it.
func checkPublicDNS(deps Deps, name string, routed map[string]string) Check {
	subject := name + " (public DNS)"
	fix := "serve creates a proxied CNAME " + name + " -> <tunnel_id>.cfargotunnel.com at start and when routes change: " +
		"check the \"public:\" lines of serve's log for an API error or a conflict"
	ips, err := deps.Lookup(name)
	if err != nil {
		return Check{Check: "public", Subject: subject, Status: Fail, Message: name + " does not resolve: " + err.Error(), Fix: fix}
	}
	if slices.ContainsFunc(ips, isCloudflare) {
		return Check{Check: "public", Subject: subject, Status: OK, Message: fmt.Sprintf("resolves to Cloudflare (%v)", ips)}
	}
	if slices.ContainsFunc(ips, net.IP.IsLoopback) {
		for d := name; d != ""; {
			if p, ok := routed[d]; ok {
				return Check{Check: "public", Subject: subject, Status: Warn,
					Message: fmt.Sprintf("%s resolves to loopback here because %s routes %s to serve's DNS listener; "+
						"viewers on the internet ask public DNS, which this machine cannot see", name, p, d),
					Fix: "from another network: dig +short " + name + " (want Cloudflare addresses)"}
			}
			_, d, _ = strings.Cut(d, ".")
		}
	}
	return Check{Check: "public", Subject: subject, Status: Fail,
		Message: fmt.Sprintf("%s resolves to %v, not Cloudflare's proxy", name, ips), Fix: fix}
}

// checkAudience reports one Access audience: key, its config.toml key, holds aud and lets in the
// public names names.
func checkAudience(key, subject string, aud, names []string) Check {
	msg := fmt.Sprintf("%s holds %d AUD tag(s); ", key, len(aud))
	if len(names) == 0 {
		msg += "no public route uses it"
	} else {
		msg += "used by " + strings.Join(names, ", ")
	}
	return Check{Check: "access", Subject: subject, Status: OK, Message: msg}
}

// checkSignIn requests https://<name>/ without cookies, as a stranger would. Access must answer
// with a redirect to the team's sign-in page, or 403. audience is the site's [public.audiences]
// name, "" for access_aud.
func checkSignIn(deps Deps, name, team, audience string) Check {
	subject := "https://" + name
	login := strings.TrimPrefix(public.TeamURL(team), "https://")
	fix := "add a Cloudflare Access application for *." + strings.SplitN(name, ".", 2)[1] +
		" (Zero Trust > Access > Applications) with your allow policy, and its AUD tag to access_aud"
	if audience != "" {
		fix = "add a Cloudflare Access application for " + name + " (Zero Trust > Access > Applications) with the allow policy of audience " +
			audience + ", and its AUD tag to " + audience + " under [public.audiences]"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, subject+"/", nil)
	if err != nil {
		return Check{Check: "public", Subject: subject, Status: Fail, Message: err.Error()}
	}
	resp, err := deps.HTTPNoRedirect(req)
	if err != nil {
		return Check{Check: "public", Subject: subject, Status: Fail, Message: "request failed: " + err.Error(),
			Fix: "check that cloudflared runs and routes every hostname to http://<listen> (a catch-all ingress rule)"}
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return Check{Check: "public", Subject: subject, Status: OK, Message: "answers 403 without sign-in"}
	case resp.StatusCode >= 300 && resp.StatusCode < 400 && loc != nil && strings.EqualFold(loc.Hostname(), login):
		return Check{Check: "public", Subject: subject, Status: OK, Message: "redirects to " + login + " to sign in"}
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return Check{Check: "public", Subject: subject, Status: Fail,
			Message: fmt.Sprintf("answers %s redirecting to %q, not to %s, without sign-in", resp.Status, resp.Header.Get("Location"), login), Fix: fix}
	}
	return Check{Check: "public", Subject: subject, Status: Fail,
		Message: fmt.Sprintf("answers %s without sign-in: no Access application covers it (serve's own check still refuses it)", resp.Status), Fix: fix}
}

// checkCloudflared asks cloudflared's metrics server whether the tunnel has a connection to
// Cloudflare's edge.
func checkCloudflared(deps Deps, metrics string) Check {
	subject := "http://" + metrics + "/ready"
	fix := "start cloudflared (its service, as installed with \"cloudflared service install\"), and check its log"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, subject, nil)
	if err != nil {
		return Check{Check: "cloudflared", Subject: subject, Status: Fail, Message: err.Error()}
	}
	resp, err := deps.HTTPDo(req)
	if err != nil {
		return Check{Check: "cloudflared", Subject: subject, Status: Fail, Message: "cloudflared does not answer: " + err.Error(), Fix: fix}
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Check{Check: "cloudflared", Subject: subject, Status: Fail,
			Message: "answers " + resp.Status + ": the tunnel has no connection to Cloudflare", Fix: fix}
	}
	return Check{Check: "cloudflared", Subject: subject, Status: OK, Message: "the tunnel is connected"}
}
