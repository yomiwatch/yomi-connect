# Yomi Connect on a VPS — design

Date: 2026-11-24. Owner decisions in a conversation; this doc records them.

## Why

Yomi Connect (pairing service, `connect.yomi.watch`) must go live so the
"Automatic" address option in yomi-server works. It needs DNS for
`<id>.s.yomi.watch` (one A record per server, short-lived TXT records for
ACME DNS-01). Cloudflare's free plan allows 200 records per new zone
(Pro/Business 3,500), which a public product outgrows quickly, so Yomi
Connect gets its own authoritative DNS. The owner wants a reproducible,
secure VPS setup and deploys triggered by GitHub releases.

Non-goals: multi-VPS high availability of the API itself, DNSSEC (possible
later with PowerDNS), monitoring dashboards. (Removing stale server records was out of scope
here; the 2026-11-25 hardening added it, see below.)

## Decisions (owner)

1. **Own DNS via PowerDNS Authoritative** (not CoreDNS: no write API; not
   self-built: correctness and abuse handling). PowerDNS with the SQLite
   backend and its HTTP API, Debian packages. Yomi Connect gets a
   `powerdns` DNS provider next to `cloudflare` and `memory`.
2. **Secondary DNS via AXFR + NOTIFY with TSIG**, provider-agnostic: any
   secondary service (Hurricane Electric, BuddyNS, Afraid.org, ClouDNS, or
   an own second server) — zero or more, configured by IP + TSIG key.
3. **No Docker on the VPS.** Caddy and PowerDNS natively from their
   official Debian repositories; Yomi Connect as one static Go binary under
   systemd. The existing `deploy/` Docker files are replaced; the
   Dockerfile stays for local use.
4. **Debian 12/13.**
5. **Security baseline:** SSH keys only, no root login, no passwords; ufw
   allowing only 22/tcp, 53/tcp+udp, 80/tcp, 443/tcp+udp; fail2ban for
   SSH; unattended security upgrades.
6. **Extras:** daily backup of both SQLite databases (14 days kept); a
   health watchdog that restarts a service that stops answering.
7. **Deploys via GitHub Actions on a published release**, plus a manual
   deploy script for emergencies.

## Architecture on the VPS

| Part | How | Listens on |
|---|---|---|
| Caddy | apt (Caddy's repo), systemd | 80, 443 — TLS for `connect.yomi.watch`, reverse proxy to 127.0.0.1:8080 |
| yomi-connect | binary in `/opt/yomi-connect/releases/<version>/`, symlink `current`, systemd unit with hardening (own system user, `ProtectSystem=strict`, `NoNewPrivileges`, `PrivateTmp`, state in `/var/lib/yomi-connect`, env file `/etc/yomi-connect/env` 0600) | 127.0.0.1:8080 |
| PowerDNS Authoritative | apt (`pdns-server`, `pdns-backend-sqlite3`), systemd | 53 udp/tcp public; API on 127.0.0.1:8081 with an API key |

- Zone `s.yomi.watch` in PowerDNS: SOA, NS records (`ns1.yomi.watch` = this
  VPS, plus each secondary's NS name), records created by Yomi Connect.
  TTL 60 s for A and TXT (as today).
- Real client IPs reach Caddy directly (no Docker proxy), so
  `YOMI_CONNECT_TRUSTED_PROXIES=127.0.0.1/32,::1/128`.
- A `GET /healthz` endpoint is added to Yomi Connect (DB reachable;
  returns 200/503) for the deploy check and the watchdog.

## Yomi Connect changes

- `internal/dns/powerdns.go`: `Provider` implementation over the PowerDNS
  HTTP API (`PATCH /api/v1/servers/localhost/zones/<zone>` with rrsets):
  `SetA` replaces the A rrset; `SetTXT` reads the TXT rrset, adds the
  value (no duplicates, `ErrTooManyTXT` above `MaxTXT`); `DeleteTXT`
  removes only that value (deletes the rrset when empty). Each change bumps
  the SOA serial (PowerDNS `SOA-EDIT-API`) so secondaries get NOTIFY.
  Unit tests against an httptest PowerDNS fake; an optional integration
  test against a real `pdns_server` when installed.
- Config: `YOMI_DNS=powerdns`, `POWERDNS_URL` (default
  `http://127.0.0.1:8081`), `POWERDNS_API_KEY`, `POWERDNS_SERVER_ID`
  (default `localhost`); clear startup error when missing.
- `GET /healthz`.
- README: new deployment section replacing "Docker and Caddy"; DNS
  delegation steps.

## Scripts (in `yomi-connect/deploy/`)

- `setup-vps.sh` — run once as root on a fresh Debian VPS (idempotent, safe
  to re-run). Inputs via a small config file `deploy/vps.env` (copied from
  `vps.env.example`): admin user name + SSH public key, domain names, NS
  names, secondary IPs + TSIG name/secret, TMDB key, backup settings.
  Steps: create the admin user (sudo, key), harden sshd (keys only, no
  root, no passwords), ufw, fail2ban, unattended-upgrades; install Caddy
  and PowerDNS from their repos; configure PowerDNS (SQLite, API on
  localhost with a generated key, AXFR/NOTIFY to the secondaries with
  TSIG, zone `s.yomi.watch` with SOA/NS); write the Caddyfile; create the
  `yomi-connect` system user, directories, env file (generated secrets
  never printed except once at the end), systemd unit; backup timer;
  watchdog timer; a restricted `deploy` user for GitHub Actions (see
  below). Prints the DNS records to create at the registrar and the GitHub
  secrets to set.
- `deploy.sh` — manual deploy from the Mac: builds `linux/<arch>` with
  `CGO_ENABLED=0`, runs tests first, uploads to the VPS as the deploy user,
  activates (same command as CI), prints the result.
- `activate` (installed on the VPS as `/usr/local/sbin/yomi-connect-activate`):
  receives a header `<version> <sha256> <base64 armored signature>` plus
  the binary on stdin, verifies the checksum and then the signature
  (`ssh-keygen -Y verify`, namespace `yomi-connect-release`, against
  `/etc/yomi-connect/release-signers`; refuses when that file is missing),
  checks `-version` in a sandboxed transient systemd unit, installs into
  `releases/<version>`, switches `current`,
  restarts, waits for `/healthz` (30 s); on failure switches back to the
  previous release and exits non-zero. Keeps the last 5 releases.
- `backup` (timer, daily): `sqlite3 .backup` of Yomi Connect's and
  PowerDNS's databases into `/var/backups/yomi-connect/<date>/`, 14 days;
  encrypted with `age` to `BACKUP_AGE_RECIPIENTS` when set (no plaintext
  kept). Off-site copies are pulled from elsewhere, never pushed.
- `watchdog` (timer, every minute): checks Yomi Connect `/healthz` and a
  PowerDNS SOA query on 127.0.0.1; restarts the failing service after 3
  consecutive failures; logs to the journal.

## GitHub Actions

`.github/workflows/release.yml`, on `release: published`:
1. Test job: `go vet`, `go test -race ./...`.
2. Build job: `CGO_ENABLED=0 GOOS=linux GOARCH=${{ vars.VPS_ARCH || 'amd64' }}`,
   version from the tag (`-ldflags -X main.version=`), sha256, build
   provenance attestation; uploads the binary and checksum as release
   assets (never overwriting existing assets).
3. Sign job, environment `release-signing` (secret `RELEASE_SIGNING_KEY`):
   signs the binary with `ssh-keygen -Y sign` and uploads `<asset>.sig`.
4. Deploy job, environment `production` (both environments restricted to
   `v*` tags, with required reviewers): SSH as the `deploy` user with `secrets.VPS_SSH_KEY`, host key
   pinned via `secrets.VPS_KNOWN_HOSTS`, host from `vars.VPS_HOST`; streams
   the binary; the `deploy` user's authorized_keys entry has a forced
   command that only runs `sudo yomi-connect-activate` (sudoers allows only
   that command), plus `restrict` (no pty, forwarding). The header carries
   the signature, so the deploy key alone cannot install code.

## DNS at the registrar (mijn.host)

- `connect.yomi.watch` A/AAAA → VPS.
- `ns1.yomi.watch` A/AAAA → VPS (glue within yomi.watch).
- `s.yomi.watch` NS → `ns1.yomi.watch` and each secondary's NS name.
- Optional `_psl.s.yomi.watch` TXT for the Public Suffix List request
  (README already describes it) — now created in PowerDNS.

## Testing

- Go: unit tests for the PowerDNS provider, config, `/healthz`.
- Scripts: `shellcheck` on all scripts in CI; a `deploy/test/` run of
  `setup-vps.sh` in a Debian container (systemd-less parts) where feasible;
  the activate script's checksum/rollback logic tested with a fake
  service.
- Manual: the owner runs `setup-vps.sh` on the real VPS, then a first
  release; the plan includes a verification checklist (dig against ns1 and
  the secondary, TLS check, pairing flow from yomi-server).

## Left to the builder

Exact PowerDNS config keys per Debian version, Caddy repo setup, script
structure and logging, arm64 support detail, how secrets are generated.

## Security hardening (2026-11-25)

After a security review the deployment was tightened; the README has the
details. Summary:

- Release signing (above), with separate deploy keys for CI and manual
  deploys (`DEPLOY_PUBKEYS`) and separate signing keys
  (`RELEASE_SIGNING_PUBKEYS`). Known limitation: the signature covers the
  binary, not the version, so a deploy-key holder can reinstall an older
  signed release.
- Caddy's admin API on a unix socket; `/healthz` 404 from outside;
  `/v1/pair/{token}` never logged; journald retention 30 days.
- PowerDNS: hashed `api-key` and `webserver-password` (plain key only in
  `/etc/yomi-connect/env`), TCP limits 512 / 4 per client / 20 s, a ufw
  hashlimit on port 53 (`DNS_RATELIMIT_QPS`, secondaries exempt).
- sshd `AllowUsers`; stricter systemd sandboxes for yomi-connect (socket
  bind and, with PowerDNS, localhost-only networking), backup and watchdog.
- Lock moved to `/run/yomi-connect-activate.lock`; `deploy.sh` pins the
  host key and refuses a dirty tree unless `--force-dirty`.
- Yomi Connect itself: a new signature format (id and nonce signed,
  replays rejected; hard cut-over for yomi-server), per-/48 and global
  limits, a janitor that removes registrations without an address after
  7 days.
