// devingress: one local HTTPS ingress for every project and worktree on a machine.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"

	"github.com/WonderPanda/devingress/internal/config"
	"github.com/WonderPanda/devingress/internal/ingress"
	"github.com/WonderPanda/devingress/internal/probe"
	"github.com/WonderPanda/devingress/internal/public"
	"github.com/WonderPanda/devingress/internal/remote"
	"github.com/WonderPanda/devingress/internal/routefile"
	"github.com/WonderPanda/devingress/internal/state"
)

// version is set by release builds via -ldflags "-X main.version=...".
var version string

const usage = `devingress: local HTTPS routing for projects and worktrees

  devingress serve                                 run the proxy (normally as a service)
  devingress up [dir] [--file F] [--slug S] [--name N]  register dir's routes, as set N if named
  devingress down [dir] [--name N | --all]         remove dir's unnamed set, set N, or all
  devingress status                                list owners and their hosts
  devingress routes [--dir D] [--host H] [--json]  query registered routes
  devingress doctor [--json]                       diagnose why a URL does not load
  devingress caddyfile                             print the rendered Caddyfile
  devingress trust [--uninstall] [--path]          trust devingress's root CA (mkcert optional)
  devingress service install|uninstall [--print]   run serve in the background: systemd or launchd
  devingress dns setup|remove <domain> [--reset-global-dns] [--print]  route a domain to serve's DNS
  devingress version                               print the version and exit
  devingress help <command>                        full help for one command
  devingress help routefile                        the devingress.toml reference

Every up/down also drops routes whose owner directory no longer exists.

Worktree hooks: run "devingress up" after the worktree's ports are assigned (they are read from
its env files at that moment) and "devingress down" before the worktree is removed. A worktree
deleted without "down" is pruned by the next up or down.

Files:
  ~/.config/devingress/config.toml          host settings: bind, http_port, https_port, ca_root,
                                            dns_listen, [remote], [public] (see the README's
                                            Remote mode and Public mode)
  $XDG_STATE_HOME/devingress                registered routes (default ~/.local/state/devingress)
  $XDG_RUNTIME_DIR/devingress/admin.sock    admin socket of the running serve
`

type command struct {
	synopsis string // after "devingress "
	help     string // after the synopsis: what it does, flags, files, exit codes, examples
	run      func(args []string, stdout io.Writer) error
}

func (c command) text() string { return "usage: devingress " + c.synopsis + "\n\n" + c.help }

var commands = map[string]command{
	"serve":     {synopsis: "serve", help: serveHelp, run: serve},
	"up":        {synopsis: "up [dir] [--file F] [--slug S] [--name N]", help: upHelp, run: up},
	"down":      {synopsis: "down [dir] [--name N | --all]", help: downHelp, run: down},
	"status":    {synopsis: "status", help: statusHelp, run: status},
	"routes":    {synopsis: "routes [--dir D] [--host H] [--json]", help: routesHelp, run: routes},
	"doctor":    {synopsis: "doctor [--json]", help: doctorHelp, run: doctorCmd},
	"caddyfile": {synopsis: "caddyfile", help: caddyfileHelp, run: caddyfile},
	"trust":     {synopsis: "trust [--uninstall] [--path]", help: trustHelp, run: trust},
	"service":   {synopsis: "service install|uninstall [--print]", help: serviceHelp, run: serviceCmd},
	"dns":       {synopsis: "dns setup|remove <domain> [--reset-global-dns] [--print]", help: dnsHelp, run: dnsCmd},
	"version":   {synopsis: "version", help: versionHelp, run: versionCmd},
}

// usageError is a bad command line: exit 2 with the command's synopsis.
type usageError struct{ error }

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	name, args := args[0], args[1:]
	switch name {
	case "-h", "--help", "help":
		return help(args, stdout, stderr)
	case "--version":
		name = "version"
	}
	cmd, ok := commands[name]
	if !ok {
		fmt.Fprintf(stderr, "devingress: unknown command %q\n\n%s", name, usage)
		return 2
	}
	err := cmd.run(args, stdout)
	var ue usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stdout, cmd.text())
		return 0
	case errors.Is(err, errDoctorFailed):
		return 1 // doctor already printed every failing check
	case errors.As(err, &ue):
		fmt.Fprintf(stderr, "devingress %s: %v\nusage: devingress %s\nRun \"devingress help %s\" for details.\n",
			name, ue.error, cmd.synopsis, name)
		return 2
	}
	fmt.Fprintf(stderr, "devingress: %v\n", err)
	return 1
}

func help(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 0:
		fmt.Fprint(stdout, usage)
		return 0
	case len(args) > 1:
		fmt.Fprintf(stderr, "devingress help: expected one topic, got %q\n\n%s", args, usage)
		return 2
	case args[0] == "routefile":
		fmt.Fprint(stdout, routefile.Help)
		return 0
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "devingress help: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	fmt.Fprint(stdout, cmd.text())
	return 0
}

// flags returns a FlagSet that reports errors to run instead of printing them.
func flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parse parses args into fs, wrapping a bad flag as a usageError. -h and
// --help come back as flag.ErrHelp.
func parse(fs *flag.FlagSet, args []string) error {
	err := fs.Parse(args)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		return usageError{err}
	}
	return err
}

// noArgs parses the command line of a command that takes no flags or arguments.
func noArgs(name string, args []string) error {
	fs := flags(name)
	if err := parse(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageError{fmt.Errorf("unexpected argument %q", fs.Arg(0))}
	}
	return nil
}

// positional parses flags that may come before, between or after positional arguments, and
// returns the positional ones.
func positional(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for len(args) > 0 {
		if err := parse(fs, args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) > 0 {
			pos, args = append(pos, args[0]), args[1:]
		}
	}
	return pos, nil
}

// dirArg parses flags that may come before or after the positional dir.
func dirArg(fs *flag.FlagSet, args []string) (string, error) {
	pos, err := positional(fs, args)
	if err != nil {
		return "", err
	}
	if len(pos) > 1 {
		return "", usageError{fmt.Errorf("expected at most one directory, got %v", pos)}
	}
	dir := "."
	if len(pos) == 1 {
		dir = pos[0]
	}
	return ownerDir(dir)
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// checkName rejects a --name that would break the "dir [name]" display.
func checkName(name string) error {
	if name != "" && !nameRe.MatchString(name) {
		return usageError{fmt.Errorf("invalid --name %q: use letters, digits, '.', '_' and '-', starting with a letter or digit", name)}
	}
	return nil
}

// ownerDir makes dir absolute and resolves symlinks so one checkout is one
// owner however it was reached; a directory that is already gone keeps its
// cleaned path.
func ownerDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return abs, nil
}

const serveHelp = `Run the proxy in the foreground until SIGINT or SIGTERM: Caddy serving every registered route on
http_port and https_port of each bind address. Normally run by the systemd unit or LaunchAgent
that "devingress service install" sets up. Only one serve runs per admin socket. On macOS, a
loopback bind address is served on the wildcard address restricted to lo0, which lets serve bind
ports below 1024 without root.

Reads the config file and the state dir, pruning owners whose directory is gone, then creates the
admin socket and keeps certificates under $XDG_DATA_HOME/devingress/caddy. up and down load new
routes into it through the admin socket.

Exit codes:
  0  stopped by SIGINT or SIGTERM
  1  already serving, a listener could not be opened, or the config was rejected
  2  bad flag or argument

Example:
  devingress serve
`

func serve(args []string, _ io.Writer) error {
	if err := noArgs("serve", args); err != nil {
		return err
	}
	return ingress.Serve()
}

const upHelp = `Register dir's routes, replacing any it registered before. dir defaults to the current
directory; it is made absolute and symlinks are resolved, so one checkout is one owner however it
is reached. Flags may come before or after dir.

An owner is dir plus a name. Without --name, up replaces dir's unnamed route set; with --name N,
it registers a separate set named N, replacing only that one, so a tool can add routes to a
checkout that already has some. Status, routes and errors show a named owner as "dir [N]".

Flags:
  --file F    route file: absolute, or relative to dir (default devingress.toml)
  --slug S    value of ${slug} (default: dir's git branch, slugified)
  --name N    register the set named N: letters, digits, '.', '_', '-', starting with a letter or
              digit (default: the unnamed set)

Reads F, the env files it names and, without --slug, dir's git branch. Takes the state
lock, prunes owners whose directory is gone, and validates every owner's routes together with
Caddy before writing the state dir. If serve is running, the new config is loaded through the
admin socket; if not, the routes are saved and apply when serve starts. A rejected change leaves
every registered route as it was. Prints each URL it registered. In remote mode (a [remote]
section in config.toml) and with remote = true in the route file, each site's line also shows
its remote URL, https://<host>.<suffix>, and a warning names each host that gets none, and why.
Likewise, each route marked public = true shows its public URL, https://<host>.<suffix> under
[public]'s suffix, and a warning names each one that gets none (no [public] section in
config.toml, no domain in the route file, or a host of more than one DNS label), and why. A
route marked public = "<audience>" also shows its audience. With [public], up fails without
registering anything when such a route names an audience config.toml's [public.audiences] does
not define, naming the host and the audience.
See "devingress help routefile" for the route file format.

Exit codes:
  0  registered, whether or not serve is running
  1  error: invalid route file, a host or prefix another checkout claims, a public audience
     config.toml does not define, or Caddy rejected it
  2  bad flag or argument

Examples:
  devingress up
  devingress up ../my-worktree --slug pr-123
  devingress up ../my-worktree --file /path/to/shared/devingress.toml
  devingress up --name coding --file devingress.coding.toml
`

func up(args []string, stdout io.Writer) error {
	fs := flags("up")
	file := fs.String("file", routefile.DefaultName, "route file: absolute, or relative to dir")
	slug := fs.String("slug", "", "value of ${slug} (default: the git branch, slugified)")
	name := fs.String("name", "", "register the route set with this name")
	dir, err := dirArg(fs, args)
	if err != nil {
		return err
	}
	if err := checkName(*name); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	owner, err := routefile.Load(dir, *file, *slug)
	if err != nil {
		return err
	}
	owner.Name = *name
	if err := checkAudiences(owner, cfg); err != nil {
		return err
	}
	res, err := ingress.Reconcile(func(owners []routefile.Owner) []routefile.Owner {
		owners = slices.DeleteFunc(owners, func(o routefile.Owner) bool { return o.Dir == dir && o.Name == *name })
		return append(owners, owner)
	})
	if err != nil {
		return err
	}
	report(stdout, res)
	for _, w := range cfg.Warnings {
		fmt.Fprintf(stdout, "  warning: %s\n", w)
	}
	var skipped []string
	for _, s := range owner.Sites {
		twin, skip := remote.Name(owner, s.Host, cfg.Suffix())
		name, pubSkip := public.Name(owner, s, cfg.PublicSuffix(), cfg.PublicAudiences())
		fmt.Fprintf(stdout, "  https://%s -> %s%s%s\n", s.Host, s.Upstream, remoteNote(twin), publicNote(name, s.Audience))
		if skip != "" {
			skipped = append(skipped, fmt.Sprintf("  warning: %s gets no remote URL: %s\n", s.Host, skip))
		}
		if pubSkip != "" {
			skipped = append(skipped, fmt.Sprintf("  warning: %s gets no public URL: %s\n", s.Host, pubSkip))
		}
	}
	for _, w := range skipped {
		fmt.Fprint(stdout, w)
	}
	for _, p := range owner.Paths {
		fmt.Fprintf(stdout, "  http://<host>%s/* -> %s\n", p.Prefix, p.Upstream)
	}
	return nil
}

const downHelp = `Remove dir's routes. dir defaults to the current directory and is resolved as up resolves it.
Run it before deleting a worktree; a worktree deleted without it is pruned by the next up or down.

Without flags, down removes only dir's unnamed route set: sets registered with "up --name" stay.

Flags:
  --name N    remove only the set named N
  --all       remove every set of dir, named or not

Takes the state lock, prunes owners whose directory is gone and removes dir's routes from the
state dir. If serve is running, the remaining routes are loaded through the admin socket; if not,
they apply when serve starts. A dir with no routes is not an error.

Exit codes:
  0  removed, or dir had no routes
  1  error reading the state dir or loading the config
  2  bad flag or argument, or --name with --all

Examples:
  devingress down
  devingress down --name coding
  devingress down --all
`

func down(args []string, stdout io.Writer) error {
	fs := flags("down")
	name := fs.String("name", "", "remove only the route set with this name")
	all := fs.Bool("all", false, "remove every route set of dir")
	dir, err := dirArg(fs, args)
	if err != nil {
		return err
	}
	if err := checkName(*name); err != nil {
		return err
	}
	if *all && *name != "" {
		return usageError{errors.New("--name and --all cannot be combined")}
	}
	match := func(o routefile.Owner) bool { return o.Dir == dir && (*all || o.Name == *name) }
	var removed []routefile.Owner
	res, err := ingress.Reconcile(func(owners []routefile.Owner) []routefile.Owner {
		return slices.DeleteFunc(owners, func(o routefile.Owner) bool {
			if match(o) {
				removed = append(removed, o)
			}
			return match(o)
		})
	})
	if err != nil {
		return err
	}
	report(stdout, res)
	for _, o := range removed {
		fmt.Fprintf(stdout, "  removed %s\n", o.Label())
	}
	if len(removed) == 0 && !slices.ContainsFunc(res.Pruned, match) {
		fmt.Fprintf(stdout, "  %s had no routes\n", routefile.Owner{Dir: dir, Name: *name}.Label())
	}
	return nil
}

// checkAudiences fails when a route of owner names an audience config.toml's [public.audiences]
// does not define, so up registers nothing that would never be published. Without [public] there
// is nothing to check against: up warns that such a route gets no public URL, as for public = true.
func checkAudiences(owner routefile.Owner, cfg config.Config) error {
	if cfg.Public == nil {
		return nil
	}
	for _, s := range owner.Sites {
		if _, ok := public.AUD(s, nil, cfg.Public.Audiences); s.Public && !ok {
			return fmt.Errorf("route %s: public = %q names an audience %s does not define: define it under [public.audiences], or change the route's public value in %s",
				s.Host, s.Audience, config.ConfigFile(), owner.File)
		}
	}
	return nil
}

// remoteNote is "  (remote https://<twin>)", or "" for a site without a twin. Tailscale forwards
// the tailnet's :443, so the remote URL never carries a port.
func remoteNote(twin string) string {
	if twin == "" {
		return ""
	}
	return "  (remote https://" + twin + ")"
}

// publicNote is "  (public https://<name>)", with ", audience <audience>" for a site that names
// one, or "" for a site without a public name. Cloudflare's edge serves the public name on :443.
func publicNote(name, audience string) string {
	switch {
	case name == "":
		return ""
	case audience != "":
		return "  (public https://" + name + ", audience " + audience + ")"
	}
	return "  (public https://" + name + ")"
}

func report(stdout io.Writer, res ingress.Result) {
	for _, o := range res.Pruned {
		fmt.Fprintf(stdout, "  pruned %s (directory is gone)\n", o.Label())
	}
	if !res.Applied {
		fmt.Fprintln(stdout, "  devingress is not serving; routes apply when `devingress serve` starts")
	}
}

const statusHelp = `Print whether serve is running, then each registered owner: its directory, route file, slug
and URLs. An owner whose directory no longer exists is marked "[gone; pruned on next up/down]".
For output a program can parse, use "devingress routes --json". In remote mode, a site with a
remote twin shows its remote URL after the upstream; in public mode, a public = true site shows
its public URL.

Each URL line starts with a marker from a TCP dial to its upstream, made now, in parallel, with a
300ms timeout: up (something accepts connections), down (nothing listens; the URL 502s) or unknown
(an upstream it cannot dial, such as a {placeholder}, a port range or a list). On a terminal the
marker is a dot, green for up, red for down and grey for unknown; when stdout is not a terminal,
or NO_COLOR is set, it is the word up, down or ?.

Reads the state dir and config.toml (a config.toml that does not load is reported, and remote
URLs are left out), checks whether the admin socket accepts connections and dials every upstream.
Changes nothing, and works whether or not serve is running.

Exit codes:
  0  printed, whatever the upstreams' state
  1  the state dir could not be read
  2  bad flag or argument

Example:
  devingress status
`

func status(args []string, stdout io.Writer) error {
	if err := noArgs("status", args); err != nil {
		return err
	}
	owners, err := state.New(config.StateDir()).List()
	if err != nil {
		return err
	}
	cfg, cfgErr := config.Load()
	if ingress.Running() {
		fmt.Fprintf(stdout, "serving (admin %s)\n", config.AdminSocket())
	} else {
		fmt.Fprintln(stdout, "not serving")
	}
	if cfgErr != nil {
		fmt.Fprintf(stdout, "warning: %v\n", cfgErr)
	}
	var upstreams []string
	for _, o := range owners {
		for _, s := range o.Sites {
			upstreams = append(upstreams, s.Upstream)
		}
		for _, p := range o.Paths {
			upstreams = append(upstreams, p.Upstream)
		}
	}
	results := probe.All(net.DialTimeout, upstreams)
	mark := plainMarker
	if isTerminal(stdout) && os.Getenv("NO_COLOR") == "" {
		mark = colorMarker
	}
	for _, o := range owners {
		gone := ""
		if _, err := os.Stat(o.Dir); err != nil {
			gone = "  [gone; pruned on next up/down]"
		}
		fmt.Fprintf(stdout, "\n%s  (%s, slug %s)%s\n", o.Label(), o.File, o.Slug, gone)
		for _, s := range o.Sites {
			twin, _ := remote.Name(o, s.Host, cfg.Suffix())
			name, _ := public.Name(o, s, cfg.PublicSuffix(), cfg.PublicAudiences())
			fmt.Fprintf(stdout, "  %s  https://%s -> %s%s%s\n", mark(results[s.Upstream]), s.Host, s.Upstream, remoteNote(twin), publicNote(name, s.Audience))
		}
		for _, p := range o.Paths {
			fmt.Fprintf(stdout, "  %s  http://<host>%s/* -> %s\n", mark(results[p.Upstream]), p.Prefix, p.Upstream)
		}
	}
	return nil
}

func plainMarker(r probe.Result) string {
	switch r {
	case probe.Up:
		return "up  "
	case probe.Down:
		return "down"
	}
	return "?   "
}

func colorMarker(r probe.Result) string {
	switch r {
	case probe.Up:
		return "\x1b[32m●\x1b[0m" // green
	case probe.Down:
		return "\x1b[31m●\x1b[0m" // red
	}
	return "\x1b[90m●\x1b[0m" // grey
}

// isTerminal reports whether w is a character device, such as a terminal.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

const caddyfileHelp = `Print the Caddyfile that config.toml and the registered routes render to: what serve loads,
except that serve first prunes owners whose directory is gone. Reads the config file and the
state dir; changes nothing, and works whether or not serve is running.

Exit codes:
  0  printed
  1  the config or state could not be read, or two owners claim the same host or prefix
  2  bad flag or argument

Example:
  devingress caddyfile
`

func caddyfile(args []string, stdout io.Writer) error {
	if err := noArgs("caddyfile", args); err != nil {
		return err
	}
	text, err := ingress.Caddyfile()
	if err != nil {
		return err
	}
	fmt.Fprint(stdout, text)
	return nil
}

const versionHelp = `Print devingress's version and exit. Same as "devingress --version".

The version is whatever a release build's "-ldflags -X main.version=..." stamped in. A binary
built with "go install .../devingress@vX.Y.Z" has no such stamp, so this falls back to that
module version from the build info; a plain "go build" has neither and prints "dev".

Exit codes:
  0  printed
  2  bad flag or argument

Example:
  devingress version
`

func versionCmd(args []string, stdout io.Writer) error {
	if err := noArgs("version", args); err != nil {
		return err
	}
	fmt.Fprintln(stdout, appVersion())
	return nil
}

// readBuildInfo is debug.ReadBuildInfo; tests replace it.
var readBuildInfo = debug.ReadBuildInfo

// appVersion is the ldflags-stamped version, the module version from build info, or "dev".
func appVersion() string {
	if version != "" {
		return version
	}
	if info, ok := readBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}
