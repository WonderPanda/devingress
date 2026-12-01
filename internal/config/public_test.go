package config

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testTunnel = "6ff42ae2-765d-4adf-8112-31c55c1551ef"

// publicSection is a complete [public] section with token_file ~/cf-token, minus the keys in drop.
func publicSection(drop ...string) string {
	lines := []string{
		`suffix = "Example.dev."`,
		`dns_provider = "cloudflare"`,
		`token_file = "~/cf-token"`,
		`tunnel_id = "` + strings.ToUpper(testTunnel) + `"`,
		`access_team = "example"`,
		`access_aud = ["aud-tag-1"]`,
		`cloudflared_metrics = "127.0.0.1:20241"`,
	}
	lines = slices.DeleteFunc(lines, func(l string) bool {
		k, _, _ := strings.Cut(l, " =")
		return slices.Contains(drop, k)
	})
	return "[public]\n" + strings.Join(lines, "\n") + "\n"
}

func TestLoadPublic(t *testing.T) {
	_, home := isolateConfig(t, publicSection())
	writeFile(t, filepath.Join(home, "cf-token"), fakeToken+"\n", 0o600)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := Public{Suffix: "example.dev", DNSProvider: "cloudflare", TokenFile: filepath.Join(home, "cf-token"), TunnelID: testTunnel,
		AccessTeam: "example", AccessAUD: []string{"aud-tag-1"}, Listen: DefaultPublicListen, CloudflaredMetrics: "127.0.0.1:20241"}
	if c.Public == nil || !equalPublic(*c.Public, want) {
		t.Errorf("public = %+v, want %+v", c.Public, want)
	}
	r := c.Render().Public
	if r == nil || r.Suffix != "example.dev" || r.Listen != "127.0.0.1:8480" || r.Team != "example" || !slices.Equal(r.AUD, want.AccessAUD) {
		t.Errorf("render options = %+v", r)
	}
	if c.PublicSuffix() != "example.dev" || c.Remote != nil || len(c.Warnings) != 0 {
		t.Errorf("config = %+v", c)
	}
}

func equalPublic(a, b Public) bool {
	return slices.Equal(a.AccessAUD, b.AccessAUD) && a.Suffix == b.Suffix && a.DNSProvider == b.DNSProvider && a.TokenFile == b.TokenFile &&
		a.TunnelID == b.TunnelID && a.AccessTeam == b.AccessTeam && a.Listen == b.Listen && a.CloudflaredMetrics == b.CloudflaredMetrics
}

// Without [public], public mode is off and renders nothing.
func TestLoadWithoutPublic(t *testing.T) {
	isolateConfig(t, "http_port = 18080\n")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Public != nil || c.Render().Public != nil || c.PublicSuffix() != "" {
		t.Errorf("public mode on without [public]: %+v", c)
	}
}

// Every load error names its key, and none quotes the token.
func TestLoadPublicErrors(t *testing.T) {
	for name, c := range map[string]struct {
		drop  []string
		extra string
		token string // "" writes no token file
		want  string
	}{
		"missing token file":  {nil, "", "", "[public]: token_file: token file"},
		"bad token":           {nil, "", "Bearer " + fakeToken, "[public]: token_file: token file"},
		"no token_file":       {[]string{"token_file"}, "", fakeToken, "[public]: token_file is required"},
		"no suffix":           {[]string{"suffix"}, "", fakeToken, "[public]: suffix is required"},
		"one-label suffix":    {[]string{"suffix"}, `suffix = "dev"`, fakeToken, `[public]: suffix "dev" is not a DNS name`},
		"other provider":      {[]string{"dns_provider"}, `dns_provider = "route53"`, fakeToken, `[public]: dns_provider "route53" is not supported`},
		"tunnel_id not UUID":  {[]string{"tunnel_id"}, `tunnel_id = "my-tunnel"`, fakeToken, `[public]: tunnel_id "my-tunnel" is not a UUID`},
		"no tunnel_id":        {[]string{"tunnel_id"}, "", fakeToken, `[public]: tunnel_id "" is not a UUID`},
		"no access_team":      {[]string{"access_team"}, "", fakeToken, `[public]: access_team "" is not a team name`},
		"team with a dot":     {[]string{"access_team"}, `access_team = "example.cloudflareaccess.com"`, fakeToken, `[public]: access_team "example.cloudflareaccess.com" is not a team name`},
		"empty access_aud":    {[]string{"access_aud"}, `access_aud = []`, fakeToken, "[public]: access_aud is empty"},
		"no access_aud":       {[]string{"access_aud"}, "", fakeToken, "[public]: access_aud is empty"},
		"blank aud":           {[]string{"access_aud"}, `access_aud = [""]`, fakeToken, `[public]: access_aud "" is not`},
		"aud with a space":    {[]string{"access_aud"}, `access_aud = ["a b"]`, fakeToken, `[public]: access_aud "a b" is not`},
		"listen on all":       {nil, `listen = "0.0.0.0:8480"`, fakeToken, `[public]: listen "0.0.0.0:8480" is not a loopback address`},
		"listen on LAN":       {nil, `listen = "192.168.1.5:8480"`, fakeToken, `[public]: listen "192.168.1.5:8480" is not a loopback address`},
		"listen by name":      {nil, `listen = "localhost:8480"`, fakeToken, `[public]: listen "localhost:8480" is not a loopback address`},
		"listen without port": {nil, `listen = "127.0.0.1"`, fakeToken, `[public]: listen "127.0.0.1" is not a loopback address`},
		"bad metrics":         {[]string{"cloudflared_metrics"}, `cloudflared_metrics = "20241"`, fakeToken, `[public]: cloudflared_metrics "20241" is not a host and port`},
	} {
		t.Run(name, func(t *testing.T) {
			_, home := isolateConfig(t, publicSection(c.drop...)+c.extra+"\n")
			if c.token != "" {
				writeFile(t, filepath.Join(home, "cf-token"), c.token, 0o600)
			}
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want one containing %q", err, c.want)
			}
			if strings.Contains(err.Error(), fakeToken) {
				t.Fatalf("error quotes the token: %v", err)
			}
		})
	}
}

func TestLoadPublicAudiences(t *testing.T) {
	_, home := isolateConfig(t, publicSection()+"\n[public.audiences]\nwork = [\"aud-tag-2\"]\npersonal = [\"aud-tag-3\", \"aud-tag-4\"]\n")
	writeFile(t, filepath.Join(home, "cf-token"), fakeToken, 0o600)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"work": {"aud-tag-2"}, "personal": {"aud-tag-3", "aud-tag-4"}}
	if !maps.EqualFunc(c.Public.Audiences, want, slices.Equal) || !slices.Equal(c.Public.AccessAUD, []string{"aud-tag-1"}) {
		t.Errorf("audiences = %q, access_aud = %q", c.Public.Audiences, c.Public.AccessAUD)
	}
	if r := c.Render().Public; !maps.EqualFunc(r.Audiences, want, slices.Equal) || !maps.EqualFunc(c.PublicAudiences(), want, slices.Equal) {
		t.Errorf("render audiences = %q, PublicAudiences = %q", r.Audiences, c.PublicAudiences())
	}
}

// Each [public.audiences] error names its key.
func TestLoadPublicAudienceErrors(t *testing.T) {
	for name, c := range map[string]struct{ audiences, want string }{
		"bad name":         {`"bad name" = ["aud-tag-2"]`, `[public]: audiences.bad name: "bad name" is not an audience name`},
		"uppercase":        {`Work = ["aud-tag-2"]`, `[public]: audiences.Work: "Work" is not an audience name`},
		"empty list":       {`personal = []`, `[public]: audiences.personal is empty`},
		"bad tag":          {`work = ["x y"]`, `[public]: audiences.work "x y" is not an Application Audience (AUD) tag`},
		"one bad of 2":     {`work = ["aud-tag-2", ""]`, `[public]: audiences.work "" is not an Application Audience (AUD) tag`},
		"not an array":     {`work = "aud-tag-2"`, `audiences`},
		"key after header": {`access_aud = ["aud-tag-2"]`, `[public]: audiences.access_aud`}, // a key after the header is an audience
	} {
		t.Run(name, func(t *testing.T) {
			_, home := isolateConfig(t, publicSection()+"\n[public.audiences]\n"+c.audiences+"\n")
			writeFile(t, filepath.Join(home, "cf-token"), fakeToken, 0o600)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want one containing %q", err, c.want)
			}
		})
	}
}

func TestLoadPublicListen(t *testing.T) {
	_, home := isolateConfig(t, publicSection()+`listen = "[::1]:9480"`+"\n")
	writeFile(t, filepath.Join(home, "cf-token"), fakeToken, 0o600)
	c, err := Load()
	if err != nil || c.Public.Listen != "[::1]:9480" {
		t.Fatalf("Load = %+v, %v", c.Public, err)
	}
}

// One token file may serve [remote] and [public]: a loose mode is warned about once. A
// [public]-only machine's token is redacted from Caddy's errors too.
func TestPublicTokenSharedAndRedacted(t *testing.T) {
	_, home := isolateConfig(t, "[remote]\nsuffix = \"machine.example.dev\"\ntoken_file = \"~/cf-token\"\n"+publicSection())
	path := filepath.Join(home, "cf-token")
	writeFile(t, path, fakeToken, 0o600)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Warnings) != 1 {
		t.Errorf("warnings = %q, want one", c.Warnings)
	}

	_, home = isolateConfig(t, publicSection())
	writeFile(t, filepath.Join(home, "cf-token"), fakeToken+"\n", 0o600)
	if c, err = Load(); err != nil {
		t.Fatal(err)
	}
	got := c.Redact(errors.New("API token '" + fakeToken + "' appears invalid")).Error()
	if strings.Contains(got, fakeToken) || !strings.Contains(got, "[redacted token]") {
		t.Errorf("Redact = %q", got)
	}
}
