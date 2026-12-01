# devingress

HTTPS for your dev servers, from one file per checkout: on this machine, on
your other devices, and for coworkers who sign in.

```toml
# devingress.toml, committed with the project
domain = "localhost"
env = [".env.local"]          # ports come from the env file your setup already writes
remote = true                 # also serve these routes to your tailnet

[[route]]
host = "web-${slug}"          # ${slug}: this checkout's git branch
to = "${WEB_PORT}"
public = true                 # also serve this one to the internet, behind sign-in

[[route]]
host = "api-${slug}"
to = "${API_PORT}"
```

`devingress up` in a worktree on branch `my-branch` gives it:

| Reach | URL | Who can open it | Turned on by |
|---|---|---|---|
| This machine | `https://web-my-branch.localhost` | you | always |
| Your devices | `https://web-my-branch.laptop.example.dev` | your phone, tablet and other machines on your [tailnet](https://tailscale.com) | `remote = true`, plus `[remote]` on the machine |
| Coworkers | `https://web-my-branch.example.dev` | people your [Cloudflare Access](https://developers.cloudflare.com/cloudflare-one/access-controls/) policy lets in, such as anyone with your work email | `public = true` on the route, plus `[public]` on the machine |

`api-my-branch` gets the first two and stays off the internet. Each route has
real, trusted TLS everywhere it is served, so cookies, OAuth redirects, service
workers and `wss://` behave as they do in production.

One process, a single Go binary with [Caddy](https://caddyserver.com) built in,
owns ports 80 and 443 for every project and worktree on the machine. A checkout
registers its routes with `devingress up`, and they go away with
`devingress down` or when the checkout's directory is deleted. Remote and public
mode are set up once per machine. The route file is the same on every machine,
and a machine without `[remote]` or `[public]` serves its routes locally only.

## What it's for

- **Many worktrees of one stack at once.** A setup hook picks each worktree's
  ports and writes its env files. `devingress.toml` reads the same values, so
  every worktree gets its own `web-<branch>`, `api-<branch>` and
  `auth-<branch>` without a hand-kept proxy config. Containers that call back
  to the host use plain-HTTP `[[path]]` routes.
- **Coding agents in parallel worktrees.** Each agent's worktree gets its own
  URLs, so agents can run and check their branches side by side. The
  `/devingress:setup` skill writes a project's route file for you.
- **Testing on your phone.** Open a branch on a phone over the tailnet with a
  publicly trusted certificate: PWA installs, service workers, camera and
  location permissions all work.
- **Showing work in progress.** Mark a route `public = true` and send a
  coworker the link. They sign in with their work email; the dev server never
  sees a request that didn't. `devingress down` takes it off the internet.
- **Apps that are always running.** A route file outside any repo
  (`devingress up <dir> --file ~/.config/devingress/<app>.toml --name <app>`)
  keeps a dashboard or internal tool at one stable name on every device.

## Install

### Linux

Download the latest release (`linux/amd64` or `linux/arm64`) and check it against its checksum:

```sh
arch=amd64   # or arm64
curl -fsSLO "https://github.com/WonderPanda/devingress/releases/latest/download/devingress_linux_$arch.tar.gz"
curl -fsSLO "https://github.com/WonderPanda/devingress/releases/latest/download/checksums.txt"
grep "devingress_linux_$arch.tar.gz" checksums.txt | sha256sum -c -
tar -xzf "devingress_linux_$arch.tar.gz" -C ~/.local/bin devingress

# Run serve at boot, as you, with the capability to bind :80/:443
devingress service install
```

Building from source with a Go toolchain stays an option:
`go install github.com/WonderPanda/devingress/cmd/devingress@latest`.

`service install` writes `/etc/systemd/system/devingress.service`, a system
unit that runs `devingress serve` as your user after Docker, turns on lingering
so `/run/user/<uid>` exists at boot, and starts it. It prints each `sudo`
command before running it; `devingress service install --print` shows the unit
and the commands without running anything. systemd grants the bind capability,
so reinstalling the binary only needs `sudo systemctl restart devingress`.
`devingress service uninstall` removes the unit.

If you set devingress up from an earlier version of this README, with a user
unit in `~/.config/systemd/user/devingress.service` and `setcap`, stop the user
unit first with `systemctl --user disable --now devingress`; `service install`
reminds you when that file exists.

### macOS

Download the latest release (`darwin/arm64` for Apple silicon, `darwin/amd64`
for Intel), check it against its checksum and put it on your `PATH`:

```sh
arch=arm64   # or amd64
curl -fsSLO "https://github.com/WonderPanda/devingress/releases/latest/download/devingress_darwin_$arch.tar.gz"
curl -fsSLO "https://github.com/WonderPanda/devingress/releases/latest/download/checksums.txt"
grep "devingress_darwin_$arch.tar.gz" checksums.txt | shasum -a 256 -c -
tar -xzf "devingress_darwin_$arch.tar.gz" -C ~/.local/bin devingress   # any directory on PATH

# Run serve at login, as you, on loopback :80/:443; no sudo
devingress service install
```

`service install` writes a LaunchAgent,
`~/Library/LaunchAgents/com.github.wonderpanda.devingress.plist`, and loads it
with `launchctl bootstrap`: serve starts now and at every login, as you, and
restarts when it fails. It logs to `~/Library/Logs/devingress.log`. No root is
needed: macOS lets a non-root process bind ports below 1024 only on the
wildcard address, so serve listens there with the socket bound to `lo0`, and
only loopback traffic reaches it. If the macOS firewall asks whether to accept
incoming connections, Deny; loopback is unaffected. After reinstalling the
binary, `launchctl kickstart -k gui/$(id -u)/com.github.wonderpanda.devingress`
runs the new one. `devingress service uninstall` removes the agent.

### Certificates, DNS and containers

**Certificates:** run `devingress trust` once. It installs devingress's own
root CA into the system store, NSS (Chrome, Firefox) and Java, asking for
`sudo` for the system store. On macOS the system store is the System keychain,
which Safari, Chrome and curl use; Firefox needs `certutil` from
`brew install nss`. If you already use
[mkcert](https://github.com/FiloSottile/mkcert) (`mkcert -install`), you can
skip this: devingress signs with mkcert's root, so everything that already
trusts mkcert trusts devingress. Node.js ignores the system store; point it at
the root with `NODE_EXTRA_CA_CERTS=$(devingress trust --path)`.

**DNS:** run `devingress dns setup example.dev` once. `serve` runs a wildcard
DNS listener (`dns_listen`, default `127.0.0.1:15353`) that answers loopback
for every name under a domain `dns setup` routed to it (REFUSED for any other
name), and `dns setup` routes your dev domain to it through a
systemd-resolved drop-in, asking for `sudo`; `--print` shows the drop-in and the
commands without running anything. If resolved has global DNS servers (e.g.
from `omarchy dns`), they are asked first and answer NXDOMAIN, so `setup`
refuses; `--reset-global-dns` clears them, which affects every lookup on the
machine. dnsmasq (`address=/example.dev/127.0.0.1`) and `*.localhost`, which
resolved, browsers and curl already resolve to loopback, still work instead.

On macOS, `dns setup` writes `/etc/resolver/example.dev` (`nameserver` and
`port` from `dns_listen`) and flushes mDNSResponder's cache, asking for
`sudo`. A per-domain resolver file wins for its domain, so there are no global
servers to clear.

Containers don't use the host's resolver; give them `extra_hosts`. To share
the routing with them, a resolved drop-in with `DNSStubListenerExtra=172.17.0.1`
makes resolved's stub listen on docker0, and containers given
`dns: 172.17.0.1` get the same per-domain routing. On macOS, Docker Desktop's
`host.docker.internal` reaches the host's loopback, so `bind` needs no extra
address for containers.

## Usage

Add a `devingress.toml` to your project:

```toml
domain = "example.dev"
env = [".env.local"]             # ${VARS} come from here, then the environment

[[route]]
host = "web-${slug}"             # ${slug} = the current git branch, slugified
to = "${WEB_PORT}"               # a bare port means localhost:<port> (127.0.0.1 or ::1)
retry = "5s"                     # ride out dev-server restarts instead of 502ing

[[route]]
host = "api-${slug}"
to = "${API_PORT}"
```

Then, from the checkout or your worktree setup/teardown hooks:

```sh
devingress up          # register this checkout's routes
devingress down        # remove them
devingress status      # every registered checkout and its URLs, each marked up or down
devingress routes      # every registered route, grouped by checkout; --dir . for this checkout's, --json for scripts
devingress doctor      # a URL doesn't load? diagnose serve, ports, DNS, certificates, upstreams
devingress dns setup example.dev   # once: resolve *.example.dev to loopback
```

Every `up`/`down` also removes the routes of checkouts that no longer exist, so
a worktree deleted with `rm -rf` is cleaned up on the next call.

In a worktree manager's hooks, that is one line each. With
[worktrunk](https://github.com/max-sixty/worktrunk):

```toml
[[pre-start]]
routes = "devingress up"         # after the hook that picks ports and writes env files

pre-remove = "devingress down"   # optional: a deleted checkout's routes go on the next call anyway
```

A tool that adds routes at runtime to a checkout that already registered some
gives its set a name, so it neither replaces nor removes the checkout's own:

```sh
devingress up --name coding --file devingress.coding.toml   # alongside this checkout's routes
devingress down --name coding                               # remove only that set
```

`down` alone removes only the checkout's unnamed set and leaves named sets in
place; `down --all` removes every set the checkout registered.

### Beyond host-to-port

```toml
[[route]]
host = "realtime-${slug}"
to = "${REALTIME_PORT}"
when = "${ENABLE_REALTIME}"      # skip unless 1/true/yes/on
protocols = ["h1"]               # pin ALPN for this host only
caddy = '''                      # raw Caddyfile site body for anything else
header Access-Control-Allow-Origin "{http.request.header.Origin}"
reverse_proxy ${upstream}
'''

[[path]]                         # plain-HTTP path routes, for containers that
prefix = "/auth-${slug}"         # call host.docker.internal instead of a hostname
to = "${AUTH_PORT}"
strip = true
proxy = 'header_down Cache-Control "max-age=45"'   # raw, inside reverse_proxy
```

devingress variables are `${NAME}`, or `${NAME:-default}` (default when unset or
empty) and `${NAME-default}` (only when unset), so a port that exists only as a
docker-compose default (`${JACKSON_PORT:-5225}`) can be written the same way here.
Caddy's own `{placeholder}` syntax passes through untouched.

`devingress help routefile` prints the full `devingress.toml` reference, and
`devingress help <command>` each command's flags, files and exit codes.

## Remote mode

Your other devices: phones, tablets and other machines on your tailnet.

Other devices on your [tailnet](https://tailscale.com) (a phone testing a PWA's
manifest and service worker, another laptop) can't reach loopback, and wouldn't
trust devingress's local CA if they could. Remote mode serves the routes you
opt in to the tailnet too, under one publicly trusted wildcard certificate. It
is off on a machine without a `[remote]` section in `config.toml`, and works on
Linux and macOS.

A route file opts in with `remote = true`. Each of its `[[route]]` hosts gets a
twin with `.<domain>` replaced by `.<suffix>`, with the same upstream, retry,
proxy, `caddy` body and protocols; `[[path]]` routes never do:

```toml
domain = "example.dev"
remote = true

[[route]]
host = "web-${slug}"   # https://web-my-branch.example.dev on this machine,
to = "${WEB_PORT}"     # https://web-my-branch.machine.example.dev on the tailnet
```

The wildcard certificate covers one label, so a host must be one DNS label
(no dots, at most 63 characters) and the file must set `domain`; `up` warns
about each host that gets no twin, and why. `up`, `status` and `routes` show
each twin's URL; `routes --json` has it as `remote_url`.

One-time setup, on each machine:

1. **A Cloudflare API token** for the zone that holds your suffix, with
   **DNS:Edit and Zone:Read** on it (Zone:Read lets the DNS module look up the
   zone's ID). Save it, and nothing else, to a file only you can read:

   ```sh
   install -m 600 /dev/null ~/.config/devingress/cloudflare-token
   $EDITOR ~/.config/devingress/cloudflare-token
   ```

   The token file is per machine: copy it by hand to each machine that sets
   `[remote]`. devingress never prints it, and `config.toml` holds only its
   path.
2. **`config.toml`:**

   ```toml
   [remote]
   suffix = "machine.example.dev"                         # remote hosts are <label>.<suffix>
   dns_provider = "cloudflare"                            # the only accepted value
   token_file = "~/.config/devingress/cloudflare-token"   # a path, never the token itself
   ```

   Use a suffix per machine, so each machine has its own wildcard record and
   certificate.
3. **Forward the tailnet's port 443 to serve**, once:

   ```sh
   tailscale serve --bg --tcp 443 tcp://127.0.0.1:443   # the target port is https_port
   ```

   On Linux this needs `sudo`, or run `sudo tailscale set --operator=$USER`
   once first; the macOS app needs no `sudo`. `--bg` keeps the forward across
   reboots. It claims the node's tailnet port 443, so Tailscale's own HTTPS
   serve and Funnel can't use 443 on that machine. devingress never runs
   `tailscale serve` itself.
4. **Restart serve** (`sudo systemctl restart devingress`, or
   `launchctl kickstart -k gui/$(id -u)/com.github.wonderpanda.devingress`),
   then run `devingress up` in a checkout with `remote = true` and check
   everything with `devingress doctor`.

serve then obtains `*.<suffix>` from Let's Encrypt through a Cloudflare DNS-01
challenge, about 10 seconds. It never asks for a certificate per host:
Certificate Transparency logs would publish every branch name. It also keeps
the `*.<suffix>` A record (DNS-only, not proxied) pointed at the machine's
tailnet IPv4, at start and whenever that address changes, and touches no other
record. Tailscale forwards raw TCP, so devingress terminates TLS on its
existing loopback listener; `bind`, the systemd unit and the LaunchAgent stay
as they are.

Every remote request reaches Caddy from `127.0.0.1`, so a route's raw `caddy`
body cannot tell remote clients apart by IP (`remote_ip`, `client_ip`).

Dev servers that check the `Host` header reject the twin's name until told
about it. For Vite, add the suffix to `server.allowedHosts`
(`allowedHosts: [".machine.example.dev"]`), or set
`__VITE_ADDITIONAL_SERVER_ALLOWED_HOSTS=.machine.example.dev` in its
environment. Vite listens only on `[::1]` by default, which is why a bare-port
`to` means `localhost:<port>`: the dial tries `127.0.0.1` and `::1`.

## Public mode

Coworkers and anyone else your Access policy lets in, from anywhere.

To show a work-in-progress app to someone who is not on your tailnet, public
mode serves the routes you mark `public = true` to the internet, at
`https://<label>.<suffix>`, through a
[Cloudflare Tunnel](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/).
Only people your
[Cloudflare Access](https://developers.cloudflare.com/cloudflare-one/access-controls/)
policy lets in can open them. It is off on a machine without a `[public]`
section in `config.toml`, works on Linux and macOS, and is independent of
remote mode.

A route opts in on its own `[[route]]` table, so a project's API, database
console or auth server stays private while its web app is public. Its public
name replaces `.<domain>` with `.<suffix>`; `[[path]]` routes never get one:

```toml
domain = "test"

[[route]]
host = "web-${slug}"   # https://web-my-branch.test on this machine,
to = "${WEB_PORT}"     # https://web-my-branch.example.dev on the internet
public = true
```

Cloudflare's free Universal SSL certificate covers the zone and its
first-level names, so a host must be one DNS label and the file must set
`domain`; `up` warns about each public route that gets no public name, and
why. `up`, `status` and `routes` show `(public https://<name>)`; `routes
--json` has it as `public_url`. Two checkouts claiming the same public name
fail the second `up`, as with any host.

One-time setup, on each machine:

1. **A Cloudflare API token** with **DNS:Edit and Zone:Read** on the zone, in
   a file only you can read, as for remote mode (step 1 above). One file can
   serve both modes.
2. **A tunnel for devingress, run by `cloudflared` as a service.** Create it
   (`cloudflared tunnel create devingress`, or in the Zero Trust dashboard)
   with one catch-all rule sending every hostname to the public listener,
   `http://127.0.0.1:8480`. A locally managed tunnel's `config.yml`:

   ```yaml
   tunnel: 6ff42ae2-765d-4adf-8112-31c55c1551ef
   credentials-file: /home/me/.cloudflared/6ff42ae2-765d-4adf-8112-31c55c1551ef.json
   metrics: 127.0.0.1:20241
   ingress:
     - service: http://127.0.0.1:8480
       originRequest:
         access:            # recommended: cloudflared checks Access too
           required: true
           teamName: example
           audTag: ["<audience tag>"]   # every audience's tags (see Audiences below)
   ```

   Each `cloudflared` on a machine needs its own `metrics` port: give
   devingress's tunnel one no other tunnel uses. Run it as a service:
   `cloudflared service install` (on Linux it runs a copy of the config from
   `/etc/cloudflared/`, so edit that one later), or a systemd user unit running
   `cloudflared tunnel --config <file> run devingress`, which needs no `sudo`.
   devingress never runs `cloudflared`,
   never reads its config, and never changes the tunnel: routes come and go
   through DNS alone. A dashboard-managed tunnel gets one catch-all public
   hostname instead.
3. **One Access application** (Zero Trust > Access > Applications, self-hosted)
   for `*.<suffix>`, with your allow policy (for example, your work email
   domain by one-time PIN). Note its Application Audience (AUD) tag. If the
   dashboard doesn't show it, finish the setup with `access_aud = ["pending"]`
   (serve refuses every public request meanwhile), run `devingress up`, and
   read it from the sign-in redirect: `curl -sI https://<name>/` answers 302 to
   a URL whose `kid` parameter is the tag. When the
   suffix is the zone itself, the application also puts sign-in in front of
   every other proxied first-level name in the zone; DNS-only records, such as
   remote mode's `*.machine.example.dev`, are unaffected.
4. **`config.toml`:**

   ```toml
   [public]
   suffix = "example.dev"                                  # public hosts are <label>.<suffix>; the zone itself
   dns_provider = "cloudflare"                             # the only accepted value
   token_file = "~/.config/devingress/cloudflare-token"    # may be the same file as [remote]
   tunnel_id = "6ff42ae2-765d-4adf-8112-31c55c1551ef"      # cloudflared tunnel list
   access_team = "example"                                 # <team>.cloudflareaccess.com
   access_aud = ["<audience tag>"]                         # the Access application's AUD tag(s)
   listen = "127.0.0.1:8480"                               # the default; loopback only
   cloudflared_metrics = "127.0.0.1:20241"                 # optional: doctor asks cloudflared /ready

   [public.audiences]                                      # optional: see Audiences below; after every [public] key
   personal = ["<tag>"]
   ```
5. **Restart serve**, run `devingress up` in a checkout with a `public = true`
   route, and check everything with `devingress doctor`.

serve then keeps one proxied CNAME, `<label>.<suffix>` →
`<tunnel_id>.cfargotunnel.com`, for each registered public name: at start,
within seconds of each `up` or `down`, and every 3 minutes, which re-creates a
record deleted by hand. It lists each name it creates in
`$XDG_STATE_HOME/devingress/public-records.json`, and deletes a record only
when its name is in that list and it still targets this tunnel. It never
changes or deletes any other record. A name that already has a record serve
did not create is left alone: one targeting another tunnel or address is
logged as a conflict, and a hand-made CNAME to this tunnel
(`cloudflared tunnel route dns`) is used as it is and never deleted (`public:`
lines of serve's log). API failures are logged once and retried.

**Enforcement fails closed.** serve itself verifies every public request's
Access token (`Cf-Access-Jwt-Assertion`: an RS256 signature by a key from
`https://<team>.cloudflareaccess.com/cdn-cgi/access/certs`, `iss` that team
domain, `aud` one of the route's audience's tags, unexpired), before the upstream or a raw
`caddy` body sees it. A request without a valid token gets 403, including when
the key set cannot be fetched and none is cached. So a public route is never
open, whatever the tunnel or Access application says. A name no public route
claims gets 404.

Public sites are plain HTTP on the loopback listener: Cloudflare's edge
terminates TLS, so `protocols` does not apply to them. Every public request
reaches Caddy from `127.0.0.1`; the viewer's address is in the
`Cf-Connecting-IP` header. Dev servers that check the `Host` header must
allow the public name: for Vite, `server.allowedHosts: [".example.dev"]`.

A public route stays public while it is registered. `devingress down`,
pruning a deleted checkout, or removing `public = true` (then `up`) deletes
its record at the next reconcile. To switch public mode off, run
`devingress down` for public routes first, then remove `[public]` and restart
serve: without `[public]` serve has no token to delete records with, so they
stay until deleted by hand (the names then answer with `cloudflared`'s 502).

### Audiences

By default every public route lets in the same viewers: anyone with a token
for `access_aud`. To limit a route to a narrower group (only you, say, while
coworkers see the rest), name an audience in `config.toml` and set the route's
`public` to its name:

```toml
[public]
suffix = "example.dev"
# ...
access_aud = ["<tag>"]          # public = true

[public.audiences]              # must come after every [public] key
personal = ["<tag>"]            # public = "personal"
work = ["<tag>", "<tag>"]       # public = "work"
```

```toml
[[route]]
host = "admin-${slug}"
to = "3001"
public = "personal"
```

`public = true` is `access_aud`, as before; `public = "<name>"` is that
audience's AUD tags. serve answers 403 to a token for any other audience, so
a coworker signed in for `access_aud` cannot open a `personal` route. A route
naming an audience this machine's `config.toml` does not define fails `up`
(nothing is registered), and one registered before its audience was removed
gets no public site and no DNS record. `devingress doctor` lists each audience
with the public names that use it. Restart serve after changing
`[public.audiences]`: serve's Caddy config follows `config.toml` only at the next
`up` or `down`, and its DNS records only when serve starts. Until then a new
audience's routes get no DNS record, and a removed audience's routes keep
serving its old tags (after the next `up` or `down`, they answer 404).

A TOML key after the `[public.audiences]` header belongs to that table, so put
it after every other `[public]` key.

serve's check narrows who gets in; it cannot widen it. Cloudflare's edge still
needs an Access application covering each hostname, and lets in whoever that
application's policy allows before serve sees the request. Give each audience
its own application: for example, one per `personal` hostname, whose policy
allows only you (an application for an exact hostname is more specific than
the `*.<suffix>` one, so Cloudflare applies it), and its AUD tag in
`personal`. A nested wildcard application such as `*.me.example.dev` would need
Advanced Certificate Manager, since Universal SSL covers first-level names
only. The tunnel's `originRequest.access.audTag` must list every audience's
tags, or be dropped: otherwise `cloudflared` rejects the other audiences'
requests before serve sees them.

`config.toml` can be shared across machines from a template (chezmoi, for
example): `[public.audiences]` the same everywhere, `tunnel_id`, `listen` and
`cloudflared_metrics` per machine.

## Coding agents

This repo is also a plugin for Claude Code and Codex. Its `/devingress:setup`
skill (`$devingress:setup` in Codex) has an agent working in another project
find that project's dev servers and ports, write its `devingress.toml`, run
`devingress up` and check the URLs with `devingress status` and
`devingress doctor`. It leaves machine setup (`service install`, `dns setup`,
`trust`) to you.

```sh
claude plugin marketplace add WonderPanda/devingress
claude plugin install devingress@devingress
claude plugin marketplace update devingress && claude plugin update devingress@devingress   # later, for changes

codex plugin marketplace add git@github.com:WonderPanda/devingress.git
codex plugin add devingress@devingress
```

## How it works

- Each `up`/`down` merges every live checkout's routes into one config and
  validates it with Caddy before touching the running server. A bad snippet, or
  two checkouts claiming the same host, fails that command while everyone
  else's routes keep serving.
- Calls are serialized with a file lock, so parallel worktree hooks are safe.
- Each local host gets its own certificate, so pinning one host to HTTP/1.1
  can't affect connections to the others. Remote twins share the `*.<suffix>`
  certificate, so a browser may send a request for one twin over another
  twin's HTTP/2 connection; in remote mode serve answers such a request (Host
  differs from the connection's TLS SNI) with 421 Misdirected Request, and the
  browser retries on a new connection that negotiates the pinned protocol.
- An unreachable upstream answers 502 (504 on a timeout) with a plain-text body
  naming the upstream and the checkout that owns the route. A raw `caddy` body
  keeps whatever error handling it writes.

Optional host settings live in `~/.config/devingress/config.toml`. Paths follow
XDG on macOS too, not `~/Library/Application Support`: config in
`~/.config/devingress`, registered routes in `~/.local/state/devingress`,
certificates in `~/.local/share/devingress`.

```toml
bind = ["127.0.0.1", "172.17.0.1"]   # default: loopback + docker0 if present
http_port = 80
https_port = 443
ca_root = "/path/to/ca"              # default: mkcert's CAROOT
dns_listen = "127.0.0.1:15353"       # serve's DNS listener; "" turns it off

[remote]                             # optional: see Remote mode
suffix = "machine.example.dev"
dns_provider = "cloudflare"
token_file = "~/.config/devingress/cloudflare-token"

[public]                             # optional: see Public mode
suffix = "example.dev"
# ...
```

`devingress caddyfile` prints the generated Caddy config.

## Compared to portless

[portless](https://github.com/vercel-labs/portless) is the better fit when your
app is a dev server it can launch: `portless run next dev` picks a port, serves
`https://myapp.localhost`, adds the branch as a subdomain in a linked worktree,
and drops the route when the process exits. No config and no hooks.

devingress is for stacks where something else starts the services: a worktree
setup hook that picks ports, writes env files and runs Docker Compose.

| | portless | devingress |
|---|---|---|
| Services it doesn't launch | One `portless alias` per service in setup, and one `--remove` each in teardown | Listed once in `devingress.toml`; `devingress up` in setup |
| Cleanup | Launched apps: when the process exits. Aliases: only when removed | When the checkout's directory is gone, on the next `up`/`down` |
| Ports | Picked when the app launches, so anything that bypasses the proxy (containers calling `host.docker.internal:<port>`) needs ports pinned per worktree by hand | Picked once by your setup; env files, Docker Compose and `devingress.toml` read the same values |
| Hostnames | `<branch>.<app>.localhost`, so names already in env files, CORS allowlists, cookie domains and OAuth redirect URIs change | Any template, such as `web-${slug}.example.dev`, so existing names stay |
| Other devices | Opt-in LAN mode (`.local` names over mDNS), and sharing through Tailscale, Funnel or ngrok | Your tailnet under your own domain (`remote = true`), and the internet only behind Cloudflare Access sign-in, which devingress checks itself (`public = true`) |
| Runtime | Node.js 24+, installed with npm | One Go binary |

Both bind ports 80 and 443, so run one per machine, or move devingress with
`http_port`/`https_port` in its host config.

## Status

Early. Runs on Linux (systemd, systemd-resolved) and macOS (launchd,
`/etc/resolver`).
