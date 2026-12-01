# Public mode, milestone 1: plan

**Outcome:**
- **Publishing:** a route marked `public = true` is reachable from the public internet at `https://<label>.<suffix>`.
- **Viewers:** only people the owner's Cloudflare Access policy lets in can open it, without being on the tailnet.
- **Taking it down:** the route goes away when it is unregistered.

**Why now:**
- **The need:** the owner shows work-in-progress apps to coworkers who are not on the tailnet.
- **What exists:** Tailscale Funnel gives one machine three public origins and no sign-in.
- **What success means:** any number of apps, each under its own hostname, gated by sign-in. Setup can take a few one-time steps.

**Milestone 1:**
- **Setup:** on a Linux or macOS machine with a tunnel, an Access app and a `[public]` section, `devingress up` in a checkout with one `public = true` route publishes it.
- **Signed-in viewer:** a browser outside the tailnet that signs in through Access gets the app.
- **Anyone else:** without signing in, a request gets the Access login or a 403.
- **Down:** `devingress down` removes the DNS record within one reconcile.

**Agreed:** pending, by the owner (see [Open questions](#open-questions)).

**Decision log:** [DECISIONS.md](DECISIONS.md)

## Constraints

- **Machines without `[public]`:** behave exactly as today. No new listener, no DNS calls, no change to the rendered Caddyfile.
- **Cloudflare is never contacted for real by an agent:** the hard rules in `CLAUDE.md` apply. No real Cloudflare API calls, no reading the real token, no touching the running serve or real state. Tests use fake tokens, a fake Cloudflare API, `cloudflared` config fixtures and scratch XDG dirs.
- **devingress never runs `cloudflared`:** not `tunnel create`, not `service install`, nothing.

## Out of scope

- Expiring shares (`devingress share --for`). See decision 7.
- devingress creating or editing the tunnel, the `cloudflared` config, or the Access application.
- Public `[[path]]` routes.
- Certificates for multi-level public names (Advanced Certificate Manager).
- Changing remote mode's behaviour or output.

## Invariants (every deliverable)

- `go build ./...`, `go test ./...`, `go test -tags e2e ./e2e/...`, `go vet ./...`, `go vet -tags e2e ./...` and `gofmt -l .` pass. CI runs them on Linux and macOS.
- The golden Caddyfiles `internal/render/testdata/local.Caddyfile` and `remote.Caddyfile` are unchanged for route files without `public = true`.
- No real token value appears in any output, error or log. The existing redaction tests stay green, and public mode gets its own.

## Tickets

### 1. A route marked `public = true` is served to signed-in viewers on the internet

Why first: it is the whole user-visible feature, roughly the size of remote mode's PR (#41, about 2.9k lines with tests), and it can only be judged end to end. The riskiest parts are covered by unit and e2e tests with fakes, plus one manual check by the owner:
- DNS ownership, which must never touch someone else's record.
- Fail-closed gating.

| #    | Criterion | Evidence | Agent can produce it unattended? |
| ---- | --------- | -------- | -------------------------------- |
| 1.1  | A `[[route]]` accepts `public = true`. The route file parses it, `devingress help routefile` documents it, and an unknown key still fails as today. | `internal/routefile` tests. `devingress help routefile` output in the PR. | yes |
| 1.2  | `config.toml` accepts `[public]` with `suffix`, `dns_provider`, `token_file`, `cloudflared_config` and `listen` (decision 8). A non-loopback `listen`, a missing file or an unsupported provider is a load error naming the key. | `internal/config` tests | yes |
| 1.3  | With `[public]` set, each `public = true` site renders a second site `http://<label>.<suffix>:<port>` bound to the `listen` address only, with the local site's upstream, retry, proxy and `caddy` body. Without `[public]`, or without `public = true`, output is byte-identical to today. | New golden `internal/render/testdata/public.Caddyfile`. Existing goldens unchanged. | yes |
| 1.4  | A request to the public listener with `Host: <label>.<suffix>` reaches the route's upstream. An unknown `Host` gets 404 with a body naming no other route. A stopped upstream gets devingress's 502 text. | e2e test against an isolated serve with `[public]` on a free loopback port, with no `cloudflared` | yes |
| 1.5  | Reconcile against a fake Cloudflare API: creates a proxied CNAME `<label>.<suffix>` → `<tunnel-id>.cfargotunnel.com` for each registered public site; deletes this tunnel's records whose site is gone; never updates or deletes a record with another target and logs the conflict; logs a failed API call once and retries; never includes the token in output. | `internal/public` (or equivalent) tests with a fake `HTTPClient` and table cases for each behaviour | yes |
| 1.6  | Reconcile creates no record when the `cloudflared` config's catch-all rule lacks `originRequest.access.required: true` with `teamName` and `audTag`, and logs why. It deletes records it owns when enforcement disappears. | Tests with `cloudflared` config fixtures: enforced, missing, `required: false`, missing aud, unreadable file | yes |
| 1.7  | `up`, `status` and `routes` show `(public https://<name>)`. `routes --json` has `public_url`. `up` warns per `public = true` host that gets no public name, with the reason (no `[public]`, no `domain`, multi-label, enforcement missing). | `cmd/devingress` tests, and CLI output in the PR | yes |
| 1.8  | `doctor` reports each of these, with a fix line: the `cloudflared` config is readable; its tunnel ID; Access enforcement; the suffix is the zone apex; each public name resolves to Cloudflare; each public URL without cookies redirects to `<team>.cloudflareaccess.com` or answers 403; the tunnel is connected. | `internal/doctor` tests with injected resolver, dialer, HTTP client and fixtures | yes |
| 1.9  | Two owners claiming the same public name fail `up` with both owners named, and the first keeps its routes. | e2e `TestConflict` extended, or a new test | yes |
| 1.10 | The README gains a "Public mode" section (setup steps, Access and enforcement, the Vite `allowedHosts` note, `Cf-Connecting-IP`), and `plugins/devingress/skills/setup/SKILL.md` documents `public = true`. | Diff; `internal/routefile/skill_test.go` passes | yes |
| 1.11 | Real end to end on the owner's machine. A real tunnel, Access app and `[public]` config; one `public = true` route. A phone off Wi-Fi and the tailnet gets the Access login, then the app after sign-in. `curl` without cookies gets a redirect or 403. After `devingress down`, the CNAME is gone from the zone within one reconcile. | Owner runs it after merge, from the PR's checklist | **no**: needs real credentials and a real tunnel |

**PR shows:**
- The new golden Caddyfile.
- `up`, `status`, `routes` and `doctor` output from a scratch-XDG run.
- Reconcile test names with one line each.
- A setup checklist the owner follows for 1.11.

**Rollback:** remove `[public]` from `config.toml` and restart serve. The routes disappear at the next reconcile and the listener closes. Or revert the PR. Delete any leftover CNAMEs targeting the tunnel by hand.

### Later (one line each, criteria written after ticket 1 lands)

- `devingress share <host> --for <duration>`: time-boxed public routes (decision 7).
- Optional: enforcement inside serve as well (decision 6's alternative), if the owner wants it.

## Stop and ask when

- `cloudflared`'s `originRequest.access` does not reject a request without a valid token in a manual check. Decision 6 then needs the in-serve alternative.
- libdns cannot list, create or delete a CNAME the way decision 5 needs, and a direct API client would be required.
- Any step would need the real token, a real Cloudflare call, `cloudflared`, `systemctl`, `sudo` or the real state dir.
- Rendering public sites changes any existing golden Caddyfile.
- A decision in the log turns out wrong in the code.

## Open questions

- **Enforcement mechanism (decision 6):** `cloudflared` enforces Access, and serve refuses to publish DNS without it. Confirm, or ask for JWT verification inside serve as well. Owner decides; the plan builds the `cloudflared` route meanwhile.
