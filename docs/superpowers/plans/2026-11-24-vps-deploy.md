# Yomi Connect VPS deployment — implementation plan

> For agentic workers: two groups run in parallel in separate worktrees; each group is one task with TDD.

**Goal:** Yomi Connect runs natively on a Debian VPS with its own authoritative DNS (PowerDNS) and deploys on GitHub releases.

**Spec:** `docs/superpowers/specs/2026-11-24-vps-deploy-design.md` (binding).

## Global constraints

- English everywhere (code, docs, scripts, commit messages). Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Go: `gofmt -l .` empty, `go vet ./...`, `go test -race ./...`. Shell: `shellcheck` clean (`#!/usr/bin/env bash`, `set -euo pipefail`).
- Shared contract between the groups (both must match exactly):
  - Binary name `yomi-connect`; version set with `-ldflags "-X main.version=<v>"` (`version` variable in `cmd/yomi-connect`, default `dev`), printed at startup and by `yomi-connect -version`.
  - `GET /healthz` → `200 {"status":"ok","version":"<v>"}` when the database answers a ping, else `503 {"status":"unavailable"}`. Not rate-limited, no CORS, no auth.
  - Env: `YOMI_CONNECT_ADDR=127.0.0.1:8080`, `YOMI_CONNECT_DB=/var/lib/yomi-connect/yomi-connect.db`, `YOMI_CONNECT_ZONE=s.yomi.watch`, `YOMI_CONNECT_TRUSTED_PROXIES=127.0.0.1/32,::1/128`, `YOMI_CONNECT_ORIGINS=*`, `YOMI_DNS=powerdns`, `POWERDNS_URL=http://127.0.0.1:8081`, `POWERDNS_API_KEY=<generated>`, `POWERDNS_SERVER_ID=localhost`, `TMDB_KEY=<optional>`.
  - PowerDNS zone name `s.yomi.watch.`, kind `Master`, `SOA-EDIT-API` = `DEFAULT` (serial bumps on API changes), API on `127.0.0.1:8081`.

## Task G — Go: PowerDNS provider, /healthz, version (worktree `../yomi-connect-g`, branch `vps-go`)

Files: `internal/dns/powerdns.go` + `_test.go`; `cmd/yomi-connect/config.go`, `main.go` + tests; `internal/api/api.go` (+ test) for `/healthz`; README Configuration table + "Setting up the DNS provider" (PowerDNS first, Cloudflare kept as alternative).

- PowerDNS provider over the HTTP API (`X-API-Key` header): `SetA` replaces the A rrset (`changetype: REPLACE`, ttl 60); `SetTXT` GETs the zone's TXT rrset for that name, no-op if the value exists, `ErrTooManyTXT` when `MaxTXT` others exist, else REPLACE with the value added (TXT content quoted per PowerDNS rules); `DeleteTXT` removes only that value (REPLACE with the rest, or `DELETE` changetype when empty). Names fully qualified with a trailing dot. Errors include the status and PowerDNS's `error` field.
- Tests against an httptest fake that keeps rrsets in memory and validates request shape (method, path `/api/v1/servers/{server}/zones/{zone}`, header, body). Same behavioural cases as the cloudflare tests (create, replace, TXT add/dedupe/limit/delete-one/delete-last).
- Optional integration test behind `YOMI_TEST_PDNS_URL`/`YOMI_TEST_PDNS_KEY` (skipped otherwise).
- Config: `YOMI_DNS=powerdns` requires `POWERDNS_API_KEY`; URL and server id default as in the contract; error text lists all three choices.
- `/healthz` and `-version` per contract.

## Task S — Scripts and workflow (worktree `../yomi-connect-s`, branch `vps-scripts`)

Files: `deploy/setup-vps.sh`, `deploy/vps.env.example`, `deploy/deploy.sh`, `deploy/activate.sh` (installed as `/usr/local/sbin/yomi-connect-activate`), `deploy/backup.sh`, `deploy/watchdog.sh`, `deploy/files/` (systemd units/timers, Caddyfile template, pdns config template, sshd drop-in, fail2ban jail, unattended-upgrades config), `.github/workflows/release.yml`, `.github/workflows/ci.yml` (vet/test/shellcheck on push/PR), `deploy/test/` (tests), README "Deployment" section replacing "Docker and Caddy"; delete `deploy/compose.yaml` and `deploy/Caddyfile` (Dockerfile stays, README notes it is for local use).

- Everything from the spec's Scripts, GitHub Actions and DNS-at-the-registrar sections. `setup-vps.sh` is idempotent, refuses to run on non-Debian or as non-root, validates `vps.env`, never locks the admin out (verifies the admin key is installed and `sshd -t` passes before reloading sshd; keeps the current session), generates secrets once (stored root-only, reused on re-run), prints the registrar DNS records and the GitHub secrets/vars (`VPS_HOST`, `VPS_KNOWN_HOSTS` from `ssh-keyscan` of itself, `VPS_SSH_KEY` instructions: the owner generates the deploy key locally and puts the public half in `vps.env`), and a final verification checklist (dig/curl commands).
- PowerDNS: SQLite DB at `/var/lib/powerdns/pdns.sqlite3` initialised from the package schema; `api=yes`, `webserver-address=127.0.0.1`, `webserver-port=8081`, `webserver-allow-from=127.0.0.1,::1`; `primary=yes` (`master=yes` on older versions — detect), `allow-axfr-ips` = secondaries, TSIG key created with `pdnsutil` and attached to the zone (`TSIG-ALLOW-AXFR`), `also-notify` = secondaries; zone created with SOA + NS records (+ `_psl` TXT if configured); `local-address` public, `disable-axfr` off only for listed IPs; response rate limiting isn't built into pdns auth — document dnsdist as a later option, keep `max-tcp-connections` sane.
- Caddy: official repo; Caddyfile `connect.yomi.watch { reverse_proxy 127.0.0.1:8080 }` with `encode`, security headers, access log to journal.
- yomi-connect systemd unit: `User=yomi-connect`, `StateDirectory=yomi-connect`, `EnvironmentFile=/etc/yomi-connect/env`, `ExecStart=/opt/yomi-connect/current/yomi-connect`, hardening (`NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`, `PrivateDevices`, `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX`, `CapabilityBoundingSet=`, `SystemCallFilter=@system-service`, `MemoryDenyWriteExecute`, `LockPersonality`), `Restart=on-failure`.
- Deploy user `deploy`: no password, authorized_keys line `restrict,command="sudo /usr/local/sbin/yomi-connect-activate" <key>`; sudoers allows only that command (NOPASSWD). activate reads `VERSION SHA256` from the first stdin line then the binary bytes (or a documented equivalent), validates version format `^v?[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$`, checksum, `-version` output matches, installs, switches, restarts, waits for `/healthz` up to 30 s, rolls back on failure, prunes to 5 releases, exits non-zero on failure with a clear message.
- backup: `sqlite3 <db> ".backup '<dest>'"` for both DBs (install `sqlite3`), 14 days retention, timer daily 03:30 with RandomizedDelaySec.
- watchdog: every minute; 3 consecutive failures (state in `/run`) → restart the service; checks `curl -fsS 127.0.0.1:8080/healthz` and `dig +short @127.0.0.1 s.yomi.watch SOA`.
- release.yml: jobs test → build (assets `yomi-connect-<version>-linux-<arch>` + `.sha256`, uploaded with `gh release upload`) → deploy (environment `production`; ssh with pinned known_hosts; pipe header + binary into `ssh deploy@host`). Pinned action versions by commit SHA where reasonable; `permissions: contents: write` only on the build job.
- deploy.sh: same build + stream from the Mac; options `--host`, `--version` (default `git describe`), `--arch`.
- Tests: shellcheck everything; `deploy/test/activate_test.sh` runs activate.sh against a temp root with a fake `systemctl`/`curl` (success, bad checksum, unhealthy → rollback, pruning); `deploy/test/setup_test.sh` checks `vps.env` validation and template rendering without touching the host (functions sourced with a `--dry-run`/test mode). A Debian container smoke run of setup-vps.sh's non-systemd parts if feasible (optional).

## Then

Controller merges both branches into `main` of yomi-connect, runs everything, final review, owner runs setup on the VPS and creates the first release.
