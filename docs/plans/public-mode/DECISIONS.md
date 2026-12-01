# Decision log: public mode, milestone 1

Decisions the milestone's ticket depends on. Each had real ambiguity and was made so the build could start without waiting for a meeting. The [plan](PLAN.md) has the ticket and its criteria.

**How to use this doc:** comment on the PR, or on a decision you disagree with. _Proceeding_ decisions are being built now. They stay cheap to change until a release tag ships public mode, after which the route-file key and `[public]` config are a format other people's files depend on.

Status: **Decided** (who, when, why) · **Proceeding** (engineering default, open to objection) · **Needs input** (who must answer; the default built meanwhile).

Names below use `example.dev` as the zone, `example` as the Cloudflare Access team and `machine.example.dev` as a remote-mode suffix.

---

## 1. Public traffic arrives through a Cloudflare Tunnel: _Decided_

**Decision:** public mode serves opted-in routes to the internet through a Cloudflare Tunnel (`cloudflared`). Tailscale Funnel is not used.

**Why:** Funnel publishes only `<node>.<tailnet>.ts.net` on ports 443, 8443 and 10000, so a machine gets three public origins, distinguished only by port and path. A tunnel routes any hostname in a Cloudflare zone to the machine, so each route keeps its own hostname, as it does locally and in remote mode. Remote mode already holds a Cloudflare API token for the same zone (`internal/remote/token.go`).

**Cost:** needs a Cloudflare zone and the `cloudflared` binary. Public traffic passes through Cloudflare.

**Alternative:** Funnel with path routing (`tailscale funnel --set-path`). Rejected: one hostname per machine, and every app must work under a sub-path.

## 2. The user runs cloudflared, once, as a service: _Decided_ (owner, at planning)

**Decision:** setup creates a tunnel dedicated to devingress and runs `cloudflared` as its own service. A locally managed tunnel (`cloudflared tunnel create <name>`) has one catch-all ingress rule; a dashboard-managed tunnel has one catch-all public hostname. Either way, everything goes to devingress's public listener (decision 4). `[public] tunnel_id` names the tunnel's UUID. devingress never starts, stops, configures or reads `cloudflared` or its config files.

**Why:** mirrors remote mode, where the user runs `tailscale serve` once and devingress never does (README "Remote mode", step 3). Because the ingress is a catch-all, the tunnel config never changes when routes come and go. Only DNS changes (decision 5).

**Cost:** one more service to install per machine. A stopped `cloudflared` shows Cloudflare's tunnel error page (1033) instead of devingress's 502 text. `doctor` reports it when `[public] cloudflared_metrics` names `cloudflared`'s metrics address, by asking its `/ready` endpoint.

**Why not read the cloudflared config:** the file devingress could read is not necessarily what `cloudflared` runs. On Linux, `cloudflared service install` runs from a copy in `/etc/cloudflared/`, and a dashboard-managed tunnel ignores local ingress rules entirely. Anything devingress decides from that file could be stale.

**Alternative:** serve supervises `cloudflared` as a child process. Rejected: more code and failure modes inside serve for a one-time setup step.

## 3. Opt-in is per `[[route]]`, with `public = true`: _Proceeding_

**Decision:** a `[[route]]` table gains `public = true`. Only those routes get a public name. `[[path]]` routes never do. `remote = true` does not imply public, and public does not imply remote. The route file must set `domain`, as remote mode requires.

**Why:** remote mode's file-level switch (`internal/routefile/routefile.go:21`) fits a tailnet, where every device is yours. A file-level public switch would publish a project's API, database console and auth server alongside the web app it was meant for.

**Cost:** a project that wants several routes public marks each one. A public web app calling a non-public API host fails for public viewers, and that is intended.

**Alternative:** file-level `public = true` like `remote`. Rejected for the reason above.

## 4. Public sites are plain HTTP on a loopback-only listener: _Proceeding_

**Decision:** serve renders each public site as `http://<public name>:<public_port>`, bound to `127.0.0.1` only, with the same upstream, `retry`, `proxy` and `caddy` body as its local site. `[public] listen` sets the port (default `127.0.0.1:8480`). `cloudflared`'s catch-all ingress points at `http://127.0.0.1:<port>`. `cloudflared` sends the request's own `Host` header unless `httpHostHeader` overrides it, so Caddy routes by hostname. Unknown hosts get a plain-text 404 naming no routes.

**Why:** TLS ends at Cloudflare's edge, and the tunnel is already encrypted. A loopback plain-HTTP listener needs no certificate for public names. It also avoids remote mode's `strict_sni_host` 421 (`internal/render/render.go:69`), which would trip if `cloudflared` dialled the HTTPS listener with one SNI for many hosts. It reuses a pattern serve already has: the plain-HTTP block for `[[path]]` routes (`internal/render/render.go:107`).

**Cost:** `protocols` is ignored for public sites, since Cloudflare's edge negotiates with the browser. Every public request reaches Caddy from `127.0.0.1`. The client IP is in `Cf-Connecting-IP`.

**Alternative:** point `cloudflared` at the HTTPS listener with `originServerName` and `noTLSVerify`. Rejected: needs certificates for public names and fights `strict_sni_host`.

## 5. DNS: one proxied CNAME per public host, kept by serve: _Decided_ (owner, at planning)

**Decision:**
- **The record:** a public host's name is `<label>.<suffix>`, where `<label>` is the host with `.<domain>` removed, under the same one-label rules as `remote.Name` (`internal/remote/remote.go:21`). serve keeps a proxied CNAME `<label>.<suffix>` → `<tunnel-id>.cfargotunnel.com` for each registered public host.
  - libdns sets `proxied` itself for `cfargotunnel.com` targets (`libdns/cloudflare` v0.2.2, `models.go:293`).
- **When serve acts:** at start, after every config reload, and on a timer, as `remote.Updater` does (`internal/remote/record.go:67`).
- **Ownership:** serve records each name it creates in the state dir (`public-records.json`). It deletes a record only when both hold: the name is in that list, and the record still targets this tunnel. It never changes or deletes any other record, including hand-made routes to the same tunnel (`cloudflared tunnel route dns`); for a name it wants, it reports a conflict instead.

**Why:** chosen over one wildcard so several machines can publish into one zone, each owning only its names. Unknown names also don't resolve to any machine. The existing token's DNS:Edit and Zone:Read scopes cover it. The tunnel target alone is not enough proof of ownership: a record made by hand for the same tunnel would match. So serve keeps its own list.

**Cost:** each new public host takes one API call and DNS propagation, usually seconds. Two machines cannot publish the same label. The second reports the conflict.

**Alternative:** one hand-made proxied wildcard `*.<suffix>` → the tunnel. Rejected: one machine owns the whole zone, and every unknown name reaches it.

**Revisit:** if Cloudflare's API rate limits bite with many worktrees, batch the reconcile.

## 6. Fail closed: serve verifies the Access token on every public request: _Decided_ (owner, at planning)

**Decision:**
- **The Access app:** setup creates a Cloudflare Access application covering the public names, with the owner's allow list. `[public] access_team` and `access_aud` (a list of audience tags) name it.
- **The check:** serve's public listener answers 403 to any request without a valid `Cf-Access-Jwt-Assertion` token. A valid token has:
  - a signature from a key at `https://<team>.cloudflareaccess.com/cdn-cgi/access/certs`, cached and refetched on an unknown `kid`
  - `iss` equal to the team domain
  - `aud` containing one of `access_aud`
  - `exp` in the future and `nbf` not in the future

  This follows [Validate JWTs](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/validating-json/).
- **Fail closed:** if the keys can't be fetched and none are cached, every public request gets a 403.
- **Recommended extra setup:** also set `cloudflared`'s own check on the catch-all rule (`originRequest.access: {required: true, teamName, audTag: [...]}`, [origin parameters](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/cloudflared-parameters/origin-parameters/)). devingress does not rely on it.
- **doctor:** checks that each public URL, requested without cookies, redirects to `<team>.cloudflareaccess.com` or answers 403.

**Why:** the owner chose fail-closed over detection. Only a check inside serve holds regardless of how `cloudflared` or the Access app is configured. The `cloudflared` check depends on a config file devingress can't see reliably (decision 2). A dev server behind a public route serves source files (Vite serves the workspace), so an open public route is a real exposure.

**Cost:**
- A JWT and JWKS dependency in serve, such as `go-jose`, as a small Caddy handler or middleware placed before every public site's body.
- A raw `caddy` body still runs only after the check.
- Requests with no Access app in front never reach the upstream, and that is intended.

**Alternative:** rely on `cloudflared`'s `originRequest.access` alone, with serve refusing to publish DNS unless the `cloudflared` config file enables it. Rejected: that file can differ from what `cloudflared` runs.

**Access app shape: _Decided_ (owner, at planning): one wildcard app on `*.<suffix>`.** One app on `*.<suffix>` covers every public name with one audience tag, and no setup is needed per route. When the suffix is the zone apex, that app also puts sign-in in front of every other proxied first-level name in the zone. DNS-only records, such as remote mode's `*.machine.example.dev`, are unaffected. Rejected alternative: one app per public name, adding each tag to `access_aud`, a setup step per route. The allow list is the owner's work email domain, by one-time code; it lives in Access, not in devingress.

## 7. A public route is public while it is registered: _Decided_ (owner, at planning)

**Decision:** no expiry. A route is public whenever it is registered on a machine with a `[public]` section and enforcement passes (decision 6). `devingress down`, pruning a deleted checkout, or removing `public = true` deletes its record at the next reconcile. Removing `[public]` from `config.toml` closes the public listener, so the names answer with `cloudflared`'s 502. serve then has no token to delete their records with, so they stay until deleted by hand. Run `devingress down` first to remove them cleanly.

**Why:** matches remote mode. Access gating makes an always-on public route acceptable.

**Cost:** a route stays public until someone takes it down. Records are left in place while serve is stopped; a stopped tunnel serves Cloudflare's error page, not the app.

**Alternative:** `devingress share <host> --for 2h`, with serve removing the record at expiry. Deferred to a later milestone if wanted.

## 8. `[public]` config, and the token: _Proceeding_

**Decision:** `config.toml` gains:

```toml
[public]
suffix = "example.dev"                                  # public hosts are <label>.<suffix>
dns_provider = "cloudflare"                             # the only accepted value
token_file = "~/.config/devingress/cloudflare-token"    # may be the same file as [remote]
tunnel_id = "6ff42ae2-765d-4adf-8112-31c55c1551ef"      # the tunnel's UUID; records target <id>.cfargotunnel.com
access_team = "example"                                 # Access team: <team>.cloudflareaccess.com
access_aud = ["<audience tag>"]                         # the Access application's AUD tag(s)
listen = "127.0.0.1:8480"                               # the public listener; loopback only
cloudflared_metrics = "127.0.0.1:20241"                 # optional: doctor asks /ready to see the tunnel is connected
```

- **Validation:** checked like `[remote]` (`internal/config/config.go:35`, `check`). `listen` must be a loopback address, `tunnel_id` a UUID, and `access_aud` non-empty.
- **Suffix and certificate coverage:** the suffix should be the zone apex. Cloudflare's free Universal SSL covers the apex and first-level names only, so `a.example.dev` works and `a.pub.example.dev` needs Advanced Certificate Manager. `doctor` warns when the suffix is below the apex.
- **Sharing with remote mode:** a suffix may equal the remote suffix's parent. The remote record is the wildcard `*.machine.example.dev` and the public record is `<label>.example.dev`, so they don't collide.

**Why:** separate from `[remote]` so either mode works alone. One token file can serve both.

**Cost:** seven keys to set once, plus one optional.

## 9. Conflicts and output: _Proceeding_

**Decision:**
- **Conflicts:** `checkConflicts` (`internal/render/render.go:225`) treats public names as hosts. Two owners claiming the same public name fail `up`, as with any duplicate host.
- **Output:** `up`, `status` and `routes` show `(public https://<name>)` next to the site, like `remoteNote`. `routes --json` gains `public_url`. `up` warns about each `public = true` host that gets no public name, and why.

**Why:** same contract as remote twins, so the CLI stays consistent.

## 10. Per-route Access audiences: `public = "<audience>"`: _Decided_ (owner, in #46)

**Decision:** `config.toml` gains `[public.audiences]`, a table of audience name to AUD tags. A route's `public` takes `true` (as before) or an audience's name:

```toml
[public]
# ...
access_aud = ["<tag>"]          # public = true

[public.audiences]
personal = ["<tag>"]            # public = "personal"
```

- **Default:** `public = true` is `access_aud`, exactly as before; `access_aud` stays required. No name is reserved.
- **State:** a site keeps `"public": true` and gains `"audience"` (omitted for `public = true`), so state files written before this load unchanged.
- **Enforcement:** each public site's `devingress_access` line carries its own audience's tags, so a token for another audience gets 403 (decision 6 is unchanged).
- **Undefined name:** with `[public]`, `up` fails before writing state when a route names an audience `config.toml` does not define. A site registered before its audience was removed gets no public name (`public.Name`), so render, the DNS reconciler and doctor all skip it: no public site, no CNAME. Without `[public]`, `public = "<name>"` warns like `public = true`.
- **doctor:** one line per audience with the public names that use it; a Fail for a public site whose audience is undefined.

**Why:** one audience per machine lets anyone allowed into one public route into all of them, so a route cannot be limited to a narrower group (only the owner) than the rest (coworkers).

**Cost:** Cloudflare's edge still needs an Access application covering each hostname with the narrower policy (serve's check narrows, it cannot widen), and the tunnel's `audTag`, when set, must list every audience's tags. serve renders `config.toml` at each `up` or `down` and its DNS reconciler reads `[public.audiences]` at start, so changing audiences needs a serve restart for the Caddy sites and records to follow.
