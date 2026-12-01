package public

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	testTeam = "example"
	testAUD  = "aud-tag-1"
)

// testKey is one RSA key of a fake Access key set, with its key ID.
type testKey struct {
	kid string
	key *rsa.PrivateKey
}

func newKey(t *testing.T, kid string) testKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return testKey{kid, k}
}

// sign makes a token as Access does: RS256 with kid in the header.
func (k testKey) sign(t *testing.T, c jwt.Claims) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: k.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", k.kid))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := jwt.Signed(signer).Claims(c).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// keyServer serves keys as Cloudflare's /cdn-cgi/access/certs does, counting requests. While
// down is set it answers 503.
type keyServer struct {
	*httptest.Server
	keys  []testKey
	hits  atomic.Int32
	down  atomic.Bool
	extra map[string]any
}

func newKeyServer(t *testing.T, keys ...testKey) *keyServer {
	ks := &keyServer{keys: keys}
	ks.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ks.hits.Add(1)
		if ks.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var set jose.JSONWebKeySet
		for _, k := range ks.keys {
			set.Keys = append(set.Keys, jose.JSONWebKey{Key: &k.key.PublicKey, KeyID: k.kid, Algorithm: "RS256", Use: "sig"})
		}
		// Cloudflare's response also carries public_cert(s), which a JSONWebKeySet ignores.
		json.NewEncoder(w).Encode(map[string]any{"keys": set.Keys, "public_cert": map[string]string{"kid": "x", "cert": "-----BEGIN CERTIFICATE-----"}})
	}))
	t.Cleanup(ks.Close)
	return ks
}

func newVerifier(ks *keyServer, now time.Time) *Verifier {
	return &Verifier{
		Issuer: TeamURL(testTeam),
		AUD:    []string{"other-app", testAUD},
		Keys:   &KeySet{URL: ks.URL, Client: ks.Client(), Now: func() time.Time { return now }},
		Now:    func() time.Time { return now },
	}
}

func claims(now time.Time) jwt.Claims {
	return jwt.Claims{
		Issuer:    TeamURL(testTeam),
		Audience:  jwt.Audience{testAUD},
		Subject:   "viewer",
		IssuedAt:  jwt.NewNumericDate(now.Add(-time.Minute)),
		NotBefore: jwt.NewNumericDate(now.Add(-time.Minute)),
		Expiry:    jwt.NewNumericDate(now.Add(time.Hour)),
	}
}

func TestVerify(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	good, rogue := newKey(t, "k1"), newKey(t, "k1") // rogue reuses good's kid with another key
	ks := newKeyServer(t, good)
	with := func(f func(*jwt.Claims)) jwt.Claims { c := claims(now); f(&c); return c }

	for _, c := range []struct {
		name   string
		token  string
		errHas string // "" for a valid token
	}{
		{"valid", good.sign(t, claims(now)), ""},
		{"several audiences, one ours", good.sign(t, with(func(c *jwt.Claims) { c.Audience = jwt.Audience{"x", testAUD} })), ""},
		{"nbf within the clock skew", good.sign(t, with(func(c *jwt.Claims) { c.NotBefore = jwt.NewNumericDate(now.Add(30 * time.Second)) })), ""},
		{"no token", "", "no Cf-Access-Jwt-Assertion header"},
		{"not a JWT", "garbage", "compact JWS format"},
		{"expired", good.sign(t, with(func(c *jwt.Claims) { c.Expiry = jwt.NewNumericDate(now.Add(-time.Second)) })), "expired"},
		{"expires now", good.sign(t, with(func(c *jwt.Claims) { c.Expiry = jwt.NewNumericDate(now) })), "expired"},
		{"no exp", good.sign(t, with(func(c *jwt.Claims) { c.Expiry = nil })), "expired"},
		{"not yet valid", good.sign(t, with(func(c *jwt.Claims) { c.NotBefore = jwt.NewNumericDate(now.Add(time.Hour)) })), "not valid yet"},
		{"wrong aud", good.sign(t, with(func(c *jwt.Claims) { c.Audience = jwt.Audience{"someone-else"} })), "audience"},
		{"wrong iss", good.sign(t, with(func(c *jwt.Claims) { c.Issuer = TeamURL("evil") })), "issuer"},
		{"bad signature", rogue.sign(t, claims(now)), "cryptographic"},
		{"unknown kid", newKey(t, "k9").sign(t, claims(now)), `no key "k9"`},
	} {
		err := newVerifier(ks, now).Verify(context.Background(), c.token)
		switch {
		case c.name == "valid" || c.name == "several audiences, one ours" || c.name == "nbf within the clock skew":
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		case err == nil:
			t.Errorf("%s: accepted", c.name)
		case !strings.Contains(err.Error(), c.errHas):
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.errHas)
		}
	}

	// Only RS256: a token signed with HS256 over the public key is refused before any key lookup.
	hs, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte("secret-secret-secret-secret-1234")}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
	tok, _ := jwt.Signed(hs).Claims(claims(now)).Serialize()
	if err := newVerifier(ks, now).Verify(context.Background(), tok); err == nil {
		t.Error("HS256 token accepted")
	}
}

// Fail closed: with the key set unreachable and nothing cached, every token is refused; the key
// set is asked at most once per minRefetch, and a later fetch lets valid tokens through.
func TestVerifyKeySetUnreachable(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	good := newKey(t, "k1")
	ks := newKeyServer(t, good)
	ks.down.Store(true)
	v := newVerifier(ks, now)
	clock := now
	v.Keys.Now = func() time.Time { return clock }
	tok := good.sign(t, claims(now))

	for range 3 {
		if err := v.Verify(context.Background(), tok); err == nil || !strings.Contains(err.Error(), "503") && !strings.Contains(err.Error(), "fetched") {
			t.Fatalf("err = %v, want a refusal", err)
		}
	}
	if n := ks.hits.Load(); n != 1 {
		t.Errorf("key set asked %d times within minRefetch, want 1", n)
	}
	ks.down.Store(false)
	clock = clock.Add(minRefetch)
	if err := v.Verify(context.Background(), tok); err != nil {
		t.Errorf("after the key set came back: %v", err)
	}
	ks.down.Store(true) // cached keys keep working while the key set is down
	if err := v.Verify(context.Background(), tok); err != nil {
		t.Errorf("with cached keys: %v", err)
	}
}

// A rotated key is fetched when a token names it, and a made-up kid costs one fetch per
// minRefetch, not one per request.
func TestKeySetRefetchesOnUnknownKid(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	k1, k2 := newKey(t, "k1"), newKey(t, "k2")
	ks := newKeyServer(t, k1)
	v := newVerifier(ks, now)
	clock := now
	v.Keys.Now = func() time.Time { return clock }
	if err := v.Verify(context.Background(), k1.sign(t, claims(now))); err != nil {
		t.Fatal(err)
	}
	ks.keys = append(ks.keys, k2) // Cloudflare rotates in a new key
	for range 5 {
		v.Verify(context.Background(), newKey(t, "made-up").sign(t, claims(now)))
	}
	if n := ks.hits.Load(); n != 1 {
		t.Errorf("key set asked %d times, want 1 (the made-up kid waits for minRefetch)", n)
	}
	clock = clock.Add(minRefetch)
	if err := v.Verify(context.Background(), k2.sign(t, claims(now))); err != nil {
		t.Errorf("rotated key: %v", err)
	}
}

func TestTeamURL(t *testing.T) {
	if got := CertsURL("example"); got != "https://example.cloudflareaccess.com/cdn-cgi/access/certs" {
		t.Errorf("CertsURL = %q", got)
	}
	if got := TeamURL("example"); got != "https://example.cloudflareaccess.com" {
		t.Errorf("TeamURL = %q", got)
	}
}
