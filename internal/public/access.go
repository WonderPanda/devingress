package public

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"go.uber.org/zap"
)

// Directive is the Caddyfile directive of the Access check, ordered before every standard
// directive, so it runs first in a public site even when the route's caddy body sets headers,
// matchers or routes of its own.
const Directive = "devingress_access"

// TokenHeader is the request header Cloudflare Access puts the signed-in viewer's token in.
const TokenHeader = "Cf-Access-Jwt-Assertion"

func init() {
	caddy.RegisterModule(Access{})
	httpcaddyfile.RegisterHandlerDirective(Directive, parseAccess)
	httpcaddyfile.RegisterDirectiveOrder(Directive, httpcaddyfile.Before, "tracing")
}

// Access is the Caddy handler every public site starts with: it answers 403 to a request without
// a valid Access token of Team for one of AUD, so nothing after it (the reverse proxy, a raw
// caddy body) sees the request. It fails closed: no key set, no entry.
type Access struct {
	Team string   `json:"team"`
	AUD  []string `json:"aud"`

	verifier *Verifier
	logger   *zap.Logger
}

func (Access) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers." + Directive, New: func() caddy.Module { return new(Access) }}
}

// Provision only looks the team's key set up: nothing is fetched until a request needs a key, so
// "devingress up" validating the config never reaches the network.
func (a *Access) Provision(ctx caddy.Context) error {
	if a.Team == "" || len(a.AUD) == 0 {
		return errors.New("devingress_access needs a team and at least one audience tag")
	}
	a.verifier = &Verifier{Issuer: TeamURL(a.Team), AUD: a.AUD, Keys: keySetFor(CertsURL(a.Team)), Now: time.Now}
	a.logger = ctx.Logger()
	return nil
}

// forbidden is the 403 body. It says what is missing and nothing about the route behind it.
const forbidden = "devingress: this route needs a Cloudflare Access sign-in, and the request carries no valid Access token.\n"

func (a *Access) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	if err := a.verifier.Verify(r.Context(), r.Header.Get(TokenHeader)); err != nil {
		a.logger.Debug("access token rejected", zap.String("host", r.Host), zap.Error(err))
		// Written here, not returned as an error: a caddy body's handle_errors must not run.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, forbidden)
		return nil
	}
	return next.ServeHTTP(w, r)
}

// parseAccess reads "devingress_access <team> <aud>...".
func parseAccess(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	a := new(Access)
	if err := a.UnmarshalCaddyfile(h.Dispenser); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *Access) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	d.Next() // the directive
	if !d.NextArg() {
		return d.ArgErr()
	}
	a.Team = d.Val()
	a.AUD = d.RemainingArgs()
	if len(a.AUD) == 0 {
		return d.ArgErr()
	}
	return nil
}

// Verifier checks a Cloudflare Access token as Cloudflare's "Validate JWTs" says: an RS256
// signature by a key of the team's key set, iss the team domain, aud one of AUD, exp in the
// future and nbf not in the future.
type Verifier struct {
	Issuer string
	AUD    []string
	Keys   *KeySet
	Now    func() time.Time
}

// skew is how far nbf and iat may be ahead of this machine's clock: a viewer who has just signed
// in is not refused because Cloudflare's clock runs a second ahead. exp gets none.
const skew = time.Minute

func (v *Verifier) Verify(ctx context.Context, token string) error {
	if token == "" {
		return errors.New("no " + TokenHeader + " header")
	}
	tok, err := jwt.ParseSigned(token, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		return err
	}
	if len(tok.Headers) != 1 {
		return errors.New("token has more than one signature")
	}
	key, err := v.Keys.Key(ctx, tok.Headers[0].KeyID)
	if err != nil {
		return err
	}
	var c jwt.Claims
	if err := tok.Claims(key, &c); err != nil {
		return err
	}
	now := v.Now()
	if err := c.ValidateWithLeeway(jwt.Expected{Issuer: v.Issuer, AnyAudience: v.AUD, Time: now}, skew); err != nil {
		return err
	}
	if c.Expiry == nil || !now.Before(c.Expiry.Time()) {
		return jwt.ErrExpired
	}
	return nil
}

// minRefetch is the least time between two fetches of a key set, so a stream of tokens with
// made-up key IDs, or a key set that does not answer, costs one request per interval.
const minRefetch = 10 * time.Second

// KeySet is a team's signing keys, fetched from URL when a token names a key it does not hold.
// Keys stay cached until a later fetch replaces them; a failed fetch keeps the old ones.
type KeySet struct {
	URL    string
	Client *http.Client
	Now    func() time.Time

	mu      sync.Mutex
	keys    jose.JSONWebKeySet
	fetched time.Time // the last fetch attempt
}

var (
	keySetsMu sync.Mutex
	keySets   = map[string]*KeySet{}
)

// keySetFor is the process's one KeySet for url, so a config reload keeps the cached keys.
func keySetFor(url string) *KeySet {
	keySetsMu.Lock()
	defer keySetsMu.Unlock()
	if ks, ok := keySets[url]; ok {
		return ks
	}
	ks := &KeySet{URL: url, Client: &http.Client{Timeout: 5 * time.Second}, Now: time.Now}
	keySets[url] = ks
	return ks
}

// Key returns the key with ID kid, fetching the key set when it holds none (at most once per
// minRefetch).
func (k *KeySet) Key(ctx context.Context, kid string) (*jose.JSONWebKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if ks := k.keys.Key(kid); len(ks) > 0 {
		return &ks[0], nil
	}
	now := k.Now()
	if !k.fetched.IsZero() && now.Sub(k.fetched) < minRefetch {
		return nil, fmt.Errorf("no key %q in the key set, fetched %s ago", kid, now.Sub(k.fetched).Round(time.Second))
	}
	k.fetched = now
	keys, err := FetchKeys(ctx, k.Client.Do, k.URL)
	if err != nil {
		return nil, err
	}
	k.keys = keys
	if ks := k.keys.Key(kid); len(ks) > 0 {
		return &ks[0], nil
	}
	return nil, fmt.Errorf("no key %q in the key set at %s", kid, k.URL)
}

// FetchKeys gets the key set at url through do. One without a key is an error.
func FetchKeys(ctx context.Context, do func(*http.Request) (*http.Response, error), url string) (jose.JSONWebKeySet, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return jose.JSONWebKeySet{}, err
	}
	resp, err := do(req)
	if err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("fetch the Access key set: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return jose.JSONWebKeySet{}, fmt.Errorf("fetch the Access key set: %s answered %s", url, resp.Status)
	}
	var keys jose.JSONWebKeySet
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&keys); err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("the Access key set at %s: %w", url, err)
	}
	if len(keys.Keys) == 0 {
		return jose.JSONWebKeySet{}, fmt.Errorf("the Access key set at %s holds no key", url)
	}
	return keys, nil
}

var (
	_ caddy.Provisioner           = (*Access)(nil)
	_ caddyhttp.MiddlewareHandler = (*Access)(nil)
	_ caddyfile.Unmarshaler       = (*Access)(nil)
)
