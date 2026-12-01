package routefile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// unsetenv unsets names for the test and restores them afterwards.
func unsetenv(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
}

func TestLoadResolvesTemplates(t *testing.T) {
	dir := write(t, map[string]string{
		".env.worktree": "VITE_PORT=10299\nexport MEDPLUM_PORT='10301'\n# ENABLE_MEDPLUM=false\nENABLE_MEDPLUM=true\n",
		"devingress.toml": `
domain = "eluve.dev"
env = [".env.worktree"]

[[route]]
host = "web-${slug}"
to = "${VITE_PORT}"
retry = "5s"

[[route]]
host = "medplum-${slug}"
to = "${MEDPLUM_PORT}"
when = "${ENABLE_MEDPLUM}"
protocols = ["h1"]
caddy = '''
header Access-Control-Allow-Origin "{http.request.header.Origin}"
reverse_proxy ${upstream}
'''

[[route]]
host = "off-${slug}"
to = "1"
when = "${NOT_SET_ANYWHERE}"

[[path]]
prefix = "/supertokens-${slug}/"
to = "host.docker.internal:3567"
strip = true
`,
	})

	o, err := Load(dir, DefaultName, "eng-1-thing")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Sites) != 2 {
		t.Fatalf("want the when-gated route skipped, got %d sites: %+v", len(o.Sites), o.Sites)
	}
	web, med := o.Sites[0], o.Sites[1]
	if web.Host != "web-eng-1-thing.eluve.dev" || web.Upstream != "localhost:10299" || web.Retry != "5s" {
		t.Errorf("web site = %+v", web)
	}
	if med.Upstream != "localhost:10301" {
		t.Errorf("quoted env value not unquoted: %q", med.Upstream)
	}
	if !strings.Contains(med.Caddy, "{http.request.header.Origin}") || !strings.Contains(med.Caddy, "reverse_proxy localhost:10301") {
		t.Errorf("raw caddy should keep Caddy placeholders and expand ${upstream}:\n%s", med.Caddy)
	}
	if len(o.Paths) != 1 || o.Paths[0].Prefix != "/supertokens-eng-1-thing" || o.Paths[0].Upstream != "host.docker.internal:3567" {
		t.Errorf("path = %+v", o.Paths)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := map[string]struct{ toml, want string }{
		"undefined variable": {`[[route]]
host = "web"
to = "${NOPE_NOT_DEFINED}"`, "NOPE_NOT_DEFINED"},
		"caddy with retry": {`[[route]]
host = "web"
to = "1"
retry = "5s"
caddy = "respond 200"`, "cannot be combined"},
		"missing host": {`[[route]]
to = "1"`, "host"},
		"relative prefix": {`[[path]]
prefix = "nope"
to = "1"`, "must start with /"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := write(t, map[string]string{"devingress.toml": c.toml})
			_, err := Load(dir, DefaultName, "s")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to mention %q", err, c.want)
			}
		})
	}
}

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"jesse/ENG-123_Fix the thing": "jesse-eng-123-fix-the-thing",
		"--main--":                    "main",
	} {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoadPaths(t *testing.T) {
	const toml = `env = [%q]

[[route]]
host = "web"
to = "${PORT}"
`
	route := func(env string) string { return fmt.Sprintf(toml, env) }
	port := func(t *testing.T, o Owner, want string) {
		t.Helper()
		if len(o.Sites) != 1 || o.Sites[0].Upstream != "localhost:"+want {
			t.Errorf("sites = %+v, want upstream localhost:%s", o.Sites, want)
		}
	}

	t.Run("absolute route file and env outside dir", func(t *testing.T) {
		dir := write(t, nil)
		elsewhere := write(t, map[string]string{".env": "PORT=1001\n"})
		other := write(t, map[string]string{"devingress.toml": route(filepath.Join(elsewhere, ".env"))})
		name := filepath.Join(other, "devingress.toml")
		o, err := Load(dir, name, "s")
		if err != nil {
			t.Fatal(err)
		}
		if o.File != name || o.Dir != dir {
			t.Errorf("File = %q, Dir = %q; want %q, %q", o.File, o.Dir, name, dir)
		}
		port(t, o, "1001")
	})

	t.Run("absolute env outside dir", func(t *testing.T) {
		elsewhere := write(t, map[string]string{".env": "PORT=1004\n"})
		dir := write(t, map[string]string{"devingress.toml": route(filepath.Join(elsewhere, ".env"))})
		o, err := Load(dir, DefaultName, "s")
		if err != nil {
			t.Fatal(err)
		}
		port(t, o, "1004")
	})

	t.Run("relative route file resolves against dir", func(t *testing.T) {
		dir := write(t, map[string]string{".env": "PORT=1002\n"})
		other := write(t, map[string]string{"devingress.toml": route(".env")})
		rel, err := filepath.Rel(dir, filepath.Join(other, "devingress.toml"))
		if err != nil {
			t.Fatal(err)
		}
		o, err := Load(dir, rel, "s")
		if err != nil {
			t.Fatal(err)
		}
		if o.File != rel {
			t.Errorf("File = %q, want %q", o.File, rel)
		}
		port(t, o, "1002")
	})

	t.Run("relative env resolves against dir when the route file is elsewhere", func(t *testing.T) {
		dir := write(t, map[string]string{".env": "PORT=1003\n"})
		other := write(t, map[string]string{"devingress.toml": route(".env"), ".env": "PORT=9999\n"})
		o, err := Load(dir, filepath.Join(other, "devingress.toml"), "s")
		if err != nil {
			t.Fatal(err)
		}
		port(t, o, "1003")
	})
}

func TestLoadDefaults(t *testing.T) {
	cases := map[string]struct{ env, to, want string }{
		":- unset":         {"", "${X:-5225}", "localhost:5225"},
		":- empty":         {"X=\n", "${X:-5225}", "localhost:5225"},
		":- set":           {"X=6000\n", "${X:-5225}", "localhost:6000"},
		"- unset":          {"", "${X-5225}", "localhost:5225"},
		"- empty":          {"X=\n", "a${X-5225}", "a"},
		"- set":            {"X=6000\n", "${X-5225}", "localhost:6000"},
		"default with : /": {"", "${UP:-host.docker.internal:5225}", "host.docker.internal:5225"},
		"empty default":    {"", "1${X:-}", "localhost:1"},
		"jackson unset":    {"", "${JACKSON_PORT:-5225}", "localhost:5225"},
		"jackson env file": {"JACKSON_PORT=6000\n", "${JACKSON_PORT:-5225}", "localhost:6000"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			unsetenv(t, "X", "UP", "JACKSON_PORT")
			dir := write(t, map[string]string{
				".env":            c.env,
				"devingress.toml": "env = [\".env\"]\n[[route]]\nhost = \"web\"\nto = \"" + c.to + "\"\n",
			})
			o, err := Load(dir, DefaultName, "s")
			if err != nil {
				t.Fatal(err)
			}
			if len(o.Sites) != 1 || o.Sites[0].Upstream != c.want {
				t.Fatalf("sites = %+v, want upstream %q", o.Sites, c.want)
			}
		})
	}
}

func TestLoadDefaultsProcessEnv(t *testing.T) {
	t.Setenv("DEVINGRESS_TEST_EMPTY", "")
	t.Setenv("DEVINGRESS_TEST_SET", "7000")
	dir := write(t, map[string]string{"devingress.toml": `
[[route]]
host = "a${DEVINGRESS_TEST_EMPTY:-b}"
to = "${DEVINGRESS_TEST_SET:-1}"

[[route]]
host = "c${DEVINGRESS_TEST_EMPTY-d}"
to = "1"
`})
	o, err := Load(dir, DefaultName, "s")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Sites) != 2 || o.Sites[0].Host != "ab" || o.Sites[0].Upstream != "localhost:7000" || o.Sites[1].Host != "c" {
		t.Fatalf("sites = %+v", o.Sites)
	}
}

func TestLoadDefaultsPrefixWhenCaddy(t *testing.T) {
	unsetenv(t, "DEVINGRESS_TEST_UNSET")
	dir := write(t, map[string]string{"devingress.toml": `
[[route]]
host = "on"
to = "1"
when = "${DEVINGRESS_TEST_UNSET:-1}"
caddy = '''
header X-Host "{http.request.host}" "{$HOME}" "{$HOME:fallback}"
header X-Default "${DEVINGRESS_TEST_UNSET:-d}"
reverse_proxy ${upstream}
'''

[[route]]
host = "off"
to = "1"
when = "${DEVINGRESS_TEST_UNSET:-0}"

[[route]]
host = "plain-off"
to = "1"
when = "${DEVINGRESS_TEST_UNSET}"

[[path]]
prefix = "${DEVINGRESS_TEST_UNSET:-/auth/x}"
to = "1"
`})
	o, err := Load(dir, DefaultName, "s")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Sites) != 1 || o.Sites[0].Host != "on" {
		t.Fatalf("want only the route enabled by its default, got %+v", o.Sites)
	}
	want := `header X-Host "{http.request.host}" "{$HOME}" "{$HOME:fallback}"
header X-Default "d"
reverse_proxy localhost:1
`
	if o.Sites[0].Caddy != want {
		t.Errorf("caddy =\n%s\nwant\n%s", o.Sites[0].Caddy, want)
	}
	if len(o.Paths) != 1 || o.Paths[0].Prefix != "/auth/x" {
		t.Errorf("paths = %+v", o.Paths)
	}
}

// public = true is per [[route]]: only that route is public, and the state JSON of a route
// without it is what it was before public mode.
func TestLoadPublic(t *testing.T) {
	dir := write(t, map[string]string{"devingress.toml": `domain = "example.dev"

[[route]]
host = "web-${slug}"
to = "3000"
public = true

[[route]]
host = "api-${slug}"
to = "3001"
`})
	o, err := Load(dir, DefaultName, "my-branch")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Sites) != 2 || !o.Sites[0].Public || o.Sites[1].Public {
		t.Fatalf("sites = %+v, want only web public", o.Sites)
	}
	pub, _ := json.Marshal(o.Sites[0])
	priv, _ := json.Marshal(o.Sites[1])
	if !strings.Contains(string(pub), `"public":true`) || strings.Contains(string(priv), "public") {
		t.Errorf("state JSON: public site %s, other site %s", pub, priv)
	}
}

// public takes true, false or an audience name; a name makes the site public to that audience.
func TestLoadPublicAudience(t *testing.T) {
	for _, c := range []struct {
		value    string
		public   bool
		audience string
		err      string
	}{
		{"true", true, "", ""},
		{"false", false, "", ""},
		{`"personal"`, true, "personal", ""},
		{`"work-2"`, true, "work-2", ""},
		{`""`, false, "", `route[0] (web.example.dev): public: "" is not an audience name`},
		{`"bad name"`, false, "", `route[0] (web.example.dev): public: "bad name" is not an audience name`},
		{`"Personal"`, false, "", `route[0] (web.example.dev): public: "Personal" is not an audience name`},
		{"3", false, "", "route[0] (web.example.dev): public: must be true, false or the name of an audience in config.toml's [public.audiences], not 3"},
		{`["personal"]`, false, "", "route[0] (web.example.dev): public: must be true, false or the name of an audience"},
	} {
		dir := write(t, map[string]string{"devingress.toml": "domain = \"example.dev\"\n\n[[route]]\nhost = \"web\"\nto = \"3000\"\npublic = " + c.value + "\n"})
		o, err := Load(dir, DefaultName, "s")
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("public = %s: err = %v, want one containing %q", c.value, err, c.err)
			}
			continue
		}
		if err != nil || len(o.Sites) != 1 || o.Sites[0].Public != c.public || o.Sites[0].Audience != c.audience {
			t.Errorf("public = %s: Load = %+v, %v; want public %v, audience %q", c.value, o.Sites, err, c.public, c.audience)
		}
	}
}

// A route turned off by when is not checked: its public value cannot fail the file.
func TestLoadPublicAudienceWhenOff(t *testing.T) {
	dir := write(t, map[string]string{"devingress.toml": "[[route]]\nhost = \"web\"\nto = \"3000\"\nwhen = \"${OFF:-}\"\npublic = 3\n"})
	if o, err := Load(dir, DefaultName, "s"); err != nil || len(o.Sites) != 0 {
		t.Errorf("Load = %+v, %v", o, err)
	}
}

// State files hold sites as JSON. One written before audiences ("public": true, no "audience")
// loads as a public = true site, and a named audience round-trips.
func TestSiteJSON(t *testing.T) {
	var old Site
	if err := json.Unmarshal([]byte(`{"host":"web.example.dev","upstream":"localhost:3000","public":true}`), &old); err != nil {
		t.Fatal(err)
	}
	if !old.Public || old.Audience != "" {
		t.Errorf("state written before audiences: %+v", old)
	}
	b, _ := json.Marshal(Site{Host: "me.example.dev", Upstream: "localhost:3000", Public: true, Audience: "personal"})
	if want := `{"host":"me.example.dev","upstream":"localhost:3000","public":true,"audience":"personal"}`; string(b) != want {
		t.Errorf("JSON = %s, want %s", b, want)
	}
	if b, _ := json.Marshal(Site{Host: "web.example.dev", Upstream: "localhost:3000", Public: true}); strings.Contains(string(b), "audience") {
		t.Errorf("public = true site JSON names an audience: %s", b)
	}
}

// An unknown key is ignored, as it was before public mode: a route file written for a newer
// devingress still registers on an older one.
func TestLoadIgnoresUnknownKeys(t *testing.T) {
	dir := write(t, map[string]string{"devingress.toml": `domain = "example.dev"
bogus = 1

[[route]]
host = "web"
to = "3000"
publik = true
`})
	o, err := Load(dir, DefaultName, "s")
	if err != nil || len(o.Sites) != 1 || o.Sites[0].Public {
		t.Fatalf("Load = %+v, %v; want the route registered, not public", o, err)
	}
}
