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

**Decision:** setup creates a locally managed tunnel (`cloudflared tunnel create <name>`) and runs `cloudflared` as its own service. Its config has one catch-all ingress rule to devingress's public listener (decision 4), with Access enforced on that rule (decision 6). devingress never starts, stops or configures `cloudflared`. It reads the `cloudflared` config file to learn the tunnel ID and to check enforcement.

**Why:** mirrors remote mode, where the user runs `tailscale serve` once and devingress never does (README "Remote mode", step 3). Because the ingress is a catch-all, the tunnel config never changes when routes come and go. Only DNS changes (decision 5).

**Cost:** one more service to install per machine. A stopped `cloudflared` shows Cloudflare's tunnel error page (1033) instead of devingress's 502 text. `doctor` reports it.

**Alternative:** serve supervises `cloudflared` as a child process. Rejected: more code and failure modes inside serve for a one-time setup step.

## 3. Opt-in is per `[[route]]`, with `public = true`: _Proceeding_

**Decision:** a `[[route]]` table gains `public = true`. Only those routes get a public name. `[[path]]` routes never do. `remote = true` does not imply public, and public does not imply remote. The route file must set `domain`, as remote mode requires.

**Why:** remote mode's file-level switch (`internal/routefile/routefile.go:21`) fits a tailnet, where every device is yours. A file-level public switch would publish a project's API, database console and auth server alongside the web app it was meant for.

**Cost:** a project that wants several routes public marks each one. A public web app calling a non-public API host fails for public viewers, and that is intended.

**Alternative:** file-level `public = true` like `remote`. Rejected for the reason above.

## 4. Public sites are plain HTTP on a loopback-only listener: _Proceeding_

**Decision:** serve renders each public site as `http://<public name>:<public_port>`, bound to `127.0.0.1` only, with the same upstream, `retry`, `proxy` and `caddy` body as its local site. `[public] listen` sets the port (default `127.0.0.1:8480`). `cloudflared`'s catch-all ingress points at `http://127.0.0.1:<port>`. `cloudflared` keeps the request's `Host` header, so Caddy routes by hostname. Unknown hosts get a plain-text 404 naming no routes.

**Why:** TLS ends at Cloudflare's edge, and the tunnel is already encrypted. A loopback plain-HTTP listener needs no certificate for public names. It also avoids remote mode's `strict_sni_host` 421 (`internal/render/render.go:69`), which would trip if `cloudflared` dialled the HTTPS listener with one SNI for many hosts. It reuses a pattern serve already has: the plain-HTTP block for `[[path]]` routes (`internal/render/render.go:107`).

**Cost:** `protocols` is ignored for public sites, since Cloudflare's edge negotiates with the browser. Every public request reaches Caddy from `127.0.0.1`. The client IP is in `Cf-Connecting-IP`.

**Alternative:** point `cloudflared` at the HTTPS listener with `originServerName` and `noTLSVerify`. Rejected: needs certificates for public names and fights `strict_sni_host`.

## 5. DNS: one proxied CNAME per public host, kept by serve: _Decided_ (owner, at planning)

**Decision:**
- **The record:** a public host's name is `<label>.<suffix>`, where `<label>` is the host with `.<domain>` removed, under the same one-label rules as `remote.Name` (`internal/remote/remote.go:21`). serve keeps a proxied CNAME `<label>.<suffix>` → `<tunnel-id>.cfargotunnel.com` for each registered public host.
  - libdns sets `proxied` itself for `cfargotunnel.com` targets (`libdns/cloudflare` v0.2.2, `models.go:293`).
- **When serve acts:** at start, after every config reload, and on a timer, as `remote.Updater` does (`internal/remote/record.go:67`).
- **Ownership:** a record is this machine's when its target is this machine's tunnel. serve creates missing records, and deletes its own records whose host is no longer registered. It never changes or deletes a record with another target; it reports a conflict instead.

**Why:** chosen over one wildcard so several machines can publish into one zone, each owning only its names. Unknown names also don't resolve to any machine. The existing token's DNS:Edit and Zone:Read scopes cover it. A CNAME target identifies the owner, so no local ownership state is needed.

**Cost:** each new public host takes one API call and DNS propagation, usually seconds. Two machines cannot publish the same label. The second reports the conflict.

**Alternative:** one hand-made proxied wildcard `*.<suffix>` → the tunnel. Rejected: one machine owns the whole zone, and every unknown name reaches it.

**Revisit:** if Cloudflare's API rate limits bite with many worktrees, batch the reconcile.

## 6. Fail closed: Access is required, and enforced at the origin: _Decided_ (owner, at planning). Mechanism _Proceeding_

**Decision:**
- **The Access app:** setup creates one Cloudflare Access application covering the public names, either `*.<suffix>` or each name, with the owner's allow list.
- **Enforcement:** `cloudflared` checks every request's `Cf-Access-Jwt-Assertion` token at the origin, using its catch-all rule's `originRequest.access` block (`required: true`, `teamName`, `audTag`).
- **No DNS without enforcement:** serve reads the `cloudflared` config file named in `[public] cloudflared_config`. It creates no public DNS record unless that file's catch-all rule has `access.required: true` with a team and audience, and it logs why. `doctor` checks the same, and that each public URL, requested without cookies, redirects to `<team>.cloudflareaccess.com` or answers 403.

**Why:** the owner chose fail-closed over detection. Cloudflare documents `cloudflared`'s origin `access` parameters as the way to validate Access tokens at a tunnel origin ([origin parameters](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/cloudflared-parameters/origin-parameters/)). That gives the fail-closed behaviour without devingress carrying its own JWT and JWKS code. Gating DNS on the config check means a route cannot go public until enforcement is in place. A dev server behind a public route serves source files (Vite serves the workspace), so an open public route is a real exposure.

**Cost:** enforcement lives in a file devingress reads but does not own. Someone editing the `cloudflared` config after serve checked it could remove it, and `doctor` would catch that. serve re-reads the file on every reconcile, so the gap is the reconcile interval.

**Alternative:** serve verifies the JWT itself, using a Caddy JWT module or a small handler fetching `https://<team>.cloudflareaccess.com/cdn-cgi/access/certs` and checking `iss`, `aud`, `exp` and `nbf` ([Validate JWTs](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/validating-json/)). Not rejected outright: it is the fallback if the owner wants enforcement inside devingress too. It costs a new dependency and key caching in serve.

**Revisit:** the owner confirms the mechanism when reviewing this plan.

## 7. A public route is public while it is registered: _Decided_ (owner, at planning)

**Decision:** no expiry. A route is public whenever it is registered on a machine with a `[public]` section and enforcement passes (decision 6). `devingress down`, pruning a deleted checkout, removing `public = true`, or removing `[public]` takes it down at the next reconcile.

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
cloudflared_config = "~/.cloudflared/config.yml"        # tunnel ID and Access enforcement are read from it
listen = "127.0.0.1:8480"                               # the public listener; loopback only
```

- **Validation:** checked like `[remote]` (`internal/config/config.go:35`, `check`). `listen` must be a loopback address.
- **Suffix and certificate coverage:** the suffix should be the zone apex. Cloudflare's free Universal SSL covers the apex and first-level names only, so `a.example.dev` works and `a.pub.example.dev` needs Advanced Certificate Manager. `doctor` warns when the suffix is below the apex.
- **Sharing with remote mode:** a suffix may equal the remote suffix's parent. The remote record is the wildcard `*.machine.example.dev` and the public record is `<label>.example.dev`, so they don't collide.

**Why:** separate from `[remote]` so either mode works alone. One token file can serve both.

**Cost:** five keys to set once.

## 9. Conflicts and output: _Proceeding_

**Decision:**
- **Conflicts:** `checkConflicts` (`internal/render/render.go:225`) treats public names as hosts. Two owners claiming the same public name fail `up`, as with any duplicate host.
- **Output:** `up`, `status` and `routes` show `(public https://<name>)` next to the site, like `remoteNote`. `routes --json` gains `public_url`. `up` warns about each `public = true` host that gets no public name, and why.

**Why:** same contract as remote twins, so the CLI stays consistent.
