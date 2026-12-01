package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const publicConfig = `https_port = 18443
[public]
suffix = "example.dev"
token_file = "cloudflare-token"
tunnel_id = "6ff42ae2-765d-4adf-8112-31c55c1551ef"
access_team = "example"
access_aud = ["aud-tag-1"]
`

// publicMachine isolates the CLI and gives it config (a config.toml, "" for none) and a token
// file. It returns the root to make checkouts under.
func publicMachine(t *testing.T, config string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(isolate(t))
	if err != nil {
		t.Fatal(err)
	}
	pinHome(t)
	t.Setenv("CAROOT", t.TempDir()) // no mkcert root: Caddy mints one in the temp data dir
	cfgDir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "devingress")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "cloudflare-token"), []byte(fakeToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if config != "" {
		if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func publicCheckout(t *testing.T, root, name, routes string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "devingress.toml"), []byte(routes), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const publicRoutes = `domain = "test"

[[route]]
host = "web-${slug}"
to = "3000"
public = true

[[route]]
host = "docs.${slug}"
to = "3001"
public = true

[[route]]
host = "api-${slug}"
to = "3002"
`

func TestPublicURLs(t *testing.T) {
	dir := publicCheckout(t, publicMachine(t, publicConfig), "app", publicRoutes)
	var all []string

	up := cli(t, "up", dir, "--slug", "my-branch")
	all = append(all, up)
	for _, want := range []string{
		"  https://web-my-branch.test -> localhost:3000  (public https://web-my-branch.example.dev)\n",
		"  https://docs.my-branch.test -> localhost:3001\n",
		"  https://api-my-branch.test -> localhost:3002\n",
		`  warning: docs.my-branch.test gets no public URL: "docs.my-branch" is 2 DNS labels, and Cloudflare's Universal SSL certificate covers one label under example.dev` + "\n",
	} {
		if !strings.Contains(up, want) {
			t.Errorf("up missing %q:\n%s", want, up)
		}
	}
	if strings.Count(up, "warning") != 1 {
		t.Errorf("up warns about a route that is not public:\n%s", up)
	}

	var publicURLs []string
	for _, r := range routesJSON(t, 0, "--dir", dir) {
		if r.PublicURL == nil {
			t.Fatalf("route without public_url: %+v", r)
		}
		publicURLs = append(publicURLs, *r.PublicURL)
	}
	if want := []string{"", "", "https://web-my-branch.example.dev"}; !slices.Equal(publicURLs, want) {
		t.Errorf("public_url of the sites (api, docs, web) = %q, want %q", publicURLs, want)
	}
	lines := routesText(t)
	all = append(all, strings.Join(lines, "\n"))
	want := []string{"https://web-my-branch.test:18443", "localhost:3000", "(public", "https://web-my-branch.example.dev)"}
	if !slices.ContainsFunc(lines, func(l string) bool { return slices.Equal(strings.Fields(l), want) }) {
		t.Errorf("routes has no line %q:\n%s", want, strings.Join(lines, "\n"))
	}

	status := cli(t, "status")
	all = append(all, status)
	if !strings.Contains(status, "https://web-my-branch.test -> localhost:3000  (public https://web-my-branch.example.dev)\n") {
		t.Errorf("status:\n%s", status)
	}

	caddy := cli(t, "caddyfile")
	all = append(all, caddy)
	for _, want := range []string{"http://web-my-branch.example.dev:8480 {\n\tbind 127.0.0.1\n\tdevingress_access example aud-tag-1\n", "http://:8480 {\n"} {
		if !strings.Contains(caddy, want) {
			t.Errorf("caddyfile missing %q:\n%s", want, caddy)
		}
	}
	for _, out := range all {
		if strings.Contains(out, fakeToken) {
			t.Fatalf("output quotes the token:\n%s", out)
		}
	}
}

// up names why each public = true host gets no public URL: no [public] section, or no domain.
func TestPublicSkipReasons(t *testing.T) {
	t.Run("no [public]", func(t *testing.T) {
		dir := publicCheckout(t, publicMachine(t, ""), "app", publicRoutes)
		up := cli(t, "up", dir, "--slug", "x")
		for _, want := range []string{
			"  https://web-x.test -> localhost:3000\n",
			"  warning: web-x.test gets no public URL: config.toml has no [public] section\n",
			"  warning: docs.x.test gets no public URL: config.toml has no [public] section\n",
		} {
			if !strings.Contains(up, want) {
				t.Errorf("up missing %q:\n%s", want, up)
			}
		}
		if caddy := cli(t, "caddyfile"); strings.Contains(caddy, "devingress_access") || strings.Contains(caddy, ":8480") {
			t.Errorf("public site rendered without [public]:\n%s", caddy)
		}
	})
	t.Run("no domain", func(t *testing.T) {
		dir := publicCheckout(t, publicMachine(t, publicConfig), "app", "[[route]]\nhost = \"web\"\nto = \"3000\"\npublic = true\n")
		up := cli(t, "up", dir, "--slug", "x")
		if want := "  warning: web gets no public URL: the route file sets no domain"; !strings.Contains(up, want) {
			t.Errorf("up missing %q:\n%s", want, up)
		}
	})
}

// Two checkouts claiming one public name: the second up fails naming both, and the first keeps
// its routes. Their local hosts differ (domains test and localhost), so only the public name
// collides.
func TestPublicConflict(t *testing.T) {
	root := publicMachine(t, publicConfig)
	first := publicCheckout(t, root, "first", publicRoutes)
	second := publicCheckout(t, root, "second", strings.Replace(publicRoutes, `domain = "test"`, `domain = "localhost"`, 1))
	cli(t, "up", first, "--slug", "x")
	code, _, stderr := runCLI(t, "up", second, "--slug", "x")
	if want := "public name web-x.example.dev is claimed by both " + first + " and " + second; code != 1 || !strings.Contains(stderr, want) {
		t.Errorf("exit %d, stderr %q; want 1 and %q", code, stderr, want)
	}
	routes := routesJSON(t, 0)
	var dirs []string
	for _, r := range routes {
		dirs = append(dirs, r.Dir)
	}
	if !slices.Contains(dirs, first) || slices.Contains(dirs, second) {
		t.Errorf("registered dirs = %q, want only %s", dirs, first)
	}
}

const audienceRoutes = `domain = "test"

[[route]]
host = "web-${slug}"
to = "3000"
public = true

[[route]]
host = "me-${slug}"
to = "3001"
public = "personal"
`

// public = "<audience>" serves the route to that audience only: up shows it, and the Caddyfile's
// Access check for it carries that audience's tags.
func TestPublicAudience(t *testing.T) {
	conf := publicConfig + "\n[public.audiences]\npersonal = [\"aud-tag-2\"]\n"
	dir := publicCheckout(t, publicMachine(t, conf), "app", audienceRoutes)
	up := cli(t, "up", dir, "--slug", "x")
	for _, want := range []string{
		"  https://web-x.test -> localhost:3000  (public https://web-x.example.dev)\n",
		"  https://me-x.test -> localhost:3001  (public https://me-x.example.dev, audience personal)\n",
	} {
		if !strings.Contains(up, want) {
			t.Errorf("up missing %q:\n%s", want, up)
		}
	}
	caddy := cli(t, "caddyfile")
	for _, want := range []string{
		"http://web-x.example.dev:8480 {\n\tbind 127.0.0.1\n\tdevingress_access example aud-tag-1\n",
		"http://me-x.example.dev:8480 {\n\tbind 127.0.0.1\n\tdevingress_access example aud-tag-2\n",
	} {
		if !strings.Contains(caddy, want) {
			t.Errorf("caddyfile missing %q:\n%s", want, caddy)
		}
	}
}

// A route naming an audience config.toml does not define fails up, naming host and audience, and
// leaves the state dir as it was.
func TestPublicAudienceUndefined(t *testing.T) {
	root := publicMachine(t, publicConfig)
	first := publicCheckout(t, root, "first", publicRoutes)
	cli(t, "up", first, "--slug", "x")
	stateDir := filepath.Join(os.Getenv("XDG_STATE_HOME"), "devingress")
	before := snapshot(t, stateDir)
	if len(before) == 0 {
		t.Fatal("first up wrote no state")
	}

	dir := publicCheckout(t, root, "app", audienceRoutes)
	code, stdout, stderr := runCLI(t, "up", dir, "--slug", "x")
	want := `route me-x.test: public = "personal" names an audience ` + filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "devingress", "config.toml") +
		" does not define: define it under [public.audiences], or change the route's public value in devingress.toml"
	if code != 1 || !strings.Contains(stderr, want) || stdout != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 1 and %q", code, stdout, stderr, want)
	}
	if after := snapshot(t, stateDir); !maps.Equal(before, after) {
		t.Errorf("state dir changed:\nbefore %q\nafter  %q", before, after)
	}
}

// Without [public] there is nothing to check a name against: up warns, as for public = true.
func TestPublicAudienceWithoutPublic(t *testing.T) {
	dir := publicCheckout(t, publicMachine(t, ""), "app", audienceRoutes)
	up := cli(t, "up", dir, "--slug", "x")
	if want := "  warning: me-x.test gets no public URL: config.toml has no [public] section\n"; !strings.Contains(up, want) {
		t.Errorf("up missing %q:\n%s", want, up)
	}
}

// snapshot maps each file under dir to its contents.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		out[path] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
