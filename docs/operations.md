# Running Yomi Connect

The runbook for the one live installation. The API it serves is in [api.md](api.md).

## The machines

| Machine | Address | Runs |
|---|---|---|
| Primary (`connect.yomi.watch`, `ns1.yomi.watch`, `tv-app.yomi.watch`) | `46.225.188.65`, `2a01:4f8:1c19:77ae::1` | Caddy, yomi-connect, PowerDNS (primary for `yomi.direct`), the TV app |
| Secondary (`ns2.yomi.watch`) | `5.222.26.46`, `2a01:4f9:c01d:1352::1` | NSD, a secondary for `yomi.direct` |

Both run Debian 12 or 13, without Docker. On the primary:

| Part | Installed from | Listens on |
|---|---|---|
| Caddy (TLS for `connect.yomi.watch`, reverse proxy; the static TV app at `tv-app.yomi.watch`) | Caddy's apt repository | 80, 443 (tcp + udp) |
| yomi-connect (static binary under systemd, hardened unit) | GitHub release, `/opt/yomi-connect/releases/<version>/` | 127.0.0.1:8080 |
| PowerDNS Authoritative 4.9 (SQLite backend, authoritative for `yomi.direct`) | `repo.powerdns.com` (`auth-49`, pinned in `/etc/apt/preferences.d/yomi-powerdns`); Debian 12's own 4.7 is too old for the API's rrset filtering | 53 (tcp + udp); API on 127.0.0.1:8081 |

The settings of both machines are in `deploy/vps.env` and `deploy/secondary.env` (ignored by git; keep them `chmod 600`). The server names live on `yomi.direct`, a domain of their own apart from `yomi.watch`, so a blocklist that acts on a whole domain after abuse of one server never hits the website, `connect.yomi.watch` or its mail.

## Day to day

- Logs: `journalctl -u yomi-connect`, `-u pdns`, `-u caddy`, `-u yomi-connect-watchdog`, `-t yomi-connect-activate`, `-t yomi-tv-activate`; on the secondary `-u nsd`.
- Health (`/healthz` answers 404 from outside): `ssh <admin>@46.225.188.65 curl -fsS 127.0.0.1:8080/healthz` gives `{"status":"ok","version":"v1.2.3"}`.
- Watchdog (every minute): `curl 127.0.0.1:8080/healthz` and `dig @127.0.0.1 yomi.direct SOA`; after 3 consecutive failures it restarts that service. Services stopped on purpose (`systemctl stop`) are left alone, and yomi-connect is not checked during a deploy. Deploys and the watchdog share the lock `/run/yomi-connect-activate.lock`.
- Changing settings (TMDB key, secondaries, PSL record, backups): edit `deploy/vps.env` and run `deploy/remote-setup.sh` (see [Setup](#setup)).
- Revoking a key: remove it from `RELEASE_SIGNING_PUBKEYS`, `DEPLOY_PUBKEYS`, `TV_RELEASE_SIGNING_PUBKEYS` or `TV_DEPLOY_PUBKEYS` and run setup again.

### Checks

```sh
dig +norecurse @46.225.188.65 yomi.direct SOA   # "aa" flag, serial
dig +norecurse @5.222.26.46 yomi.direct SOA     # the secondary: same serial
dig +trace yomi.direct NS                       # delegation from .direct
ssh <admin>@46.225.188.65 'sudo systemctl status yomi-connect pdns caddy; sudo ufw status; sudo fail2ban-client status sshd; systemctl list-timers "yomi-connect-*"'
```

Then pair a TV from yomi-server with the "Automatic" address option.

### Abuse

Every server that turns on internet access gets a public name under `yomi.direct` with a valid certificate. To keep that from becoming free hosting for phishing:

- Only servers that really run Yomi are published: the public A record is written after the proof check described under the address update in [api.md](api.md#status-codes-per-endpoint), and checked again daily.
- Reports go to **abuse@yomi.watch** (the README and the `server_blocked` error message name it).
- The [Public Suffix List](#public-suffix-list) entry keeps action against one server from spreading to the others.

Block a server by its id (the first label of `<id>.yomi.direct`), with the service's configuration:

```sh
sudo systemd-run --pipe --wait --quiet -p User=yomi-connect -p UMask=0077 -p EnvironmentFile=/etc/yomi-connect/env \
    /opt/yomi-connect/current/yomi-connect block <id> phishing, report of 2026-11-26
sudo systemd-run --pipe --wait --quiet -p User=yomi-connect -p UMask=0077 -p EnvironmentFile=/etc/yomi-connect/env \
    /opt/yomi-connect/current/yomi-connect unblock <id>
```

`block` stores the block with the reason (all further words), then deletes both A records and the ACME TXT values; from then on every signed request of that server, pairing claims included, gets 403 `server_blocked`, and the janitor never removes it (so its key cannot register again). It takes effect in the running service at once. If DNS fails, it says so: run it again. `unblock` points both names at the stored LAN IP again (a server without a LAN IP stays without names until its next update) and lifts the block; a public address needs a new check, which the server's next update brings. Both are logged (`server blocked` / `server unblocked`, in the journal of the transient unit).

### Backups

- Daily around 03:30: `sqlite3 .backup` of `/var/lib/yomi-connect/yomi-connect.db` and `/var/lib/powerdns/pdns.sqlite3`, checked with `PRAGMA integrity_check`, gzipped and encrypted with age (`/var/backups/yomi-connect/<YYYY-MM-DD>/<name>.sqlite3.gz.age`, recipients in `/etc/yomi-connect/backup-recipients`), 14 days kept. The private key is `~/yomi-backup.agekey` on the Mac and never goes to the VPS. The PowerDNS backup contains the TSIG secret.
- Off-site: the backups are on the same disk, so pull them: `rsync -a --rsync-path='sudo rsync' <admin>@46.225.188.65:/var/backups/yomi-connect/ ./yomi-backups/`. Keep more than 14 days off-site, so that a compromise noticed late still leaves clean backups. (Better, if this is ever automated: a `backup-pull` user with `restrict,command="rrsync -ro /var/backups/yomi-connect"`, so the puller needs no sudo.)
- Restore: stop the service (`yomi-connect` or `pdns`), remove stale `-wal` and `-shm` files next to the database, `age -d -i ~/yomi-backup.agekey <file>.age | gunzip -c > <db>` on the Mac and copy it over, `chown` it to `yomi-connect` or `pdns`, start the service.

## Releases and deploys

Publishing a GitHub release (tag `v1.2.3`; the format `v?MAJOR.MINOR.PATCH[-suffix]` is enforced) runs `.github/workflows/release.yml`: tests, a static `linux/<VPS_ARCH>` build with the version embedded (`-ldflags "-X main.version=<tag>"`), the binary, its `.sha256` and a build provenance attestation (`gh attestation verify <file> --repo yomiwatch/yomi-connect`), then a `sign` job in the `release-signing` environment that signs the binary (`ssh-keygen -Y sign`, namespace `yomi-connect-release`) and attaches `<asset>.sig`, and then the deploy job in the `production` environment. Release assets are never overwritten; prereleases are built and signed but not deployed, and promoting a prerelease to a release deploys its binary and signature. The deploy job streams `"<version> <sha256> <signature>"` plus the binary over SSH to the `deploy` user, whose only command is `yomi-connect-activate`. That:

1. checks the header and the checksum, then the signature against `/etc/yomi-connect/release-signers` (it refuses when that file is missing, empty or writable by others), and only then makes the binary executable and checks, in a sandboxed transient unit, that `yomi-connect -version` reports the same version;
2. installs it as `/opt/yomi-connect/releases/<version>/yomi-connect` and switches the `current` symlink;
3. restarts the service and waits up to 30 s for `GET /healthz` to return 200 with the new version;
4. on failure switches back to the previous release, restarts it and exits non-zero (the workflow fails, with the service log in its output);
5. keeps the last 5 releases.

Manual deploy from the Mac (emergencies; runs vet and tests, builds, signs with your own release key and uses the same activate command):

```sh
deploy/deploy.sh --host 46.225.188.65 [--version v1.2.3] [--force-dirty] [--skip-tests]
```

It uses `~/.ssh/yomi-connect-release` to sign, `~/.ssh/yomi-connect-manual-deploy` to log in and `~/.ssh/yomi-connect-known_hosts` for the host key (never accepted on first use); `--signing-key`, `--identity`, `--known-hosts` (or `YOMI_SIGNING_KEY`, `YOMI_DEPLOY_IDENTITY`, `YOMI_KNOWN_HOSTS`) override them, and with a `.pub` file as signing key the key comes from ssh-agent. The working tree must be clean unless `--force-dirty` (the version then ends in `.dirty`).

Rollback, on the VPS: `sudo yomi-connect-activate --list` and `sudo yomi-connect-activate --switch v1.2.2`.

Known limitation: the signature covers the binary, not the version string, so whoever holds a deploy key can reinstall an older signed release (a downgrade, never unsigned code).

### Release notes

`CHANGELOG.md` holds them, written while working: each change a user notices gets an entry under `## [Unreleased]` in the same commit (rules in `CLAUDE.md`). The `notes` job of the release workflow uses it:

| Step | What happens |
|------|--------------|
| While working | entries under `[Unreleased]`: New Features, Changes & Improvements, Bug Fixes, Security |
| Release or prerelease published, description empty | `scripts/changelog.sh notes vX.Y.Z` becomes the description (headings one level up), plus the *Full Changelog* link |
| `released` (a release, or a promoted prerelease) | `scripts/changelog.sh release vX.Y.Z` moves `[Unreleased]` under `[X.Y.Z] - date` and commits `Changelog: vX.Y.Z` to main |
| No entries | `scripts/release-notes.sh` drafts the notes from the commits since the previous release, grouped by `Area:` prefix |
| A description you wrote yourself | left alone |

- A prerelease (`-rc.1`) shows the `[Unreleased]` entries and leaves them there for the release.
- `notes` warns "could not push the changelog": run `scripts/changelog.sh release vX.Y.Z` on main and commit `CHANGELOG.md`.

### Keys

| Key (on the Mac) | Used for | Listed on the VPS in |
|---|---|---|
| `~/.ssh/yomi-connect-deploy` (no passphrase) | GitHub Actions logs in as `deploy` | `DEPLOY_PUBKEYS` |
| `~/.ssh/yomi-connect-manual-deploy` | `deploy.sh` logs in as `deploy` | `DEPLOY_PUBKEYS` |
| `~/.ssh/yomi-connect-release` | Your own release signatures (Connect and TV app) | `RELEASE_SIGNING_PUBKEYS`, `TV_RELEASE_SIGNING_PUBKEYS` |
| `~/.ssh/yomi-connect-release-ci` (no passphrase) | CI release signatures | `RELEASE_SIGNING_PUBKEYS` |
| `~/.ssh/yomi-tv-deploy`, `~/.ssh/yomi-tv-manual-deploy` | yomi-tv's Actions and its `scripts/deploy-tv.sh` log in as `deploy-tv` | `TV_DEPLOY_PUBKEYS` |
| `~/.ssh/yomi-tv-release-ci` (no passphrase) | yomi-tv's CI release signatures | `TV_RELEASE_SIGNING_PUBKEYS` |
| `~/yomi-backup.agekey` | Decrypting backups | its public key in `BACKUP_AGE_RECIPIENTS` |

Deploy keys can only activate signed releases; signing keys decide which binaries the VPS accepts, so a stolen deploy key alone cannot install code.

### GitHub

In the repository settings (yomi-tv has the same, with its own keys):

- Environment `production`: secrets `VPS_SSH_KEY` (the private CI deploy key) and `VPS_KNOWN_HOSTS` (the host key lines printed by `setup-vps.sh`).
- Environment `release-signing`: secret `RELEASE_SIGNING_KEY` (the private CI signing key). Separate from `production`, so the deploy key and the signing key are never in the same job.
- Both environments only for tags `v*`, with required reviewers. Without the tag rule a workflow on any branch could declare the environment and read its secrets.
- A tag ruleset for `v*`, so only maintainers can create, move or delete release tags (GitHub runs the workflow file from the tagged commit).
- Variables: `VPS_HOST` (the IPv4 address, not a name: `VPS_KNOWN_HOSTS` pins the key for that address), `VPS_ARCH` (default `amd64`), `VPS_SSH_PORT` (only if not 22).
- Dependabot (`.github/dependabot.yml`) updates actions, Docker base images and Go modules weekly.

## TV app

The Yomi TV app (repository yomi-tv, a static Vite build) is served from the primary at `tv-app.yomi.watch`. Its releases work like Connect's, with separate users, keys and namespaces, so a yomi-tv deploy key cannot activate Connect and a signature made for one never validates the other:

| | Connect | TV app |
|---|---|---|
| Deploy user | `deploy` | `deploy-tv` |
| Forced command (sudoers: exactly this, no arguments) | `yomi-connect-activate` | `yomi-tv-activate` |
| Signers file, namespace | `/etc/yomi-connect/release-signers`, `yomi-connect-release` | `/etc/yomi-connect/tv-release-signers`, `yomi-tv-release` |
| Releases | `/opt/yomi-connect/releases/<version>/` | `/var/www/yomi-tv/releases/<version>/` |

A yomi-tv release (its `.github/workflows/release.yml`) builds `yomi-tv-<tag>.tar.gz` of `dist/`, signs it and streams it to `deploy-tv`. `yomi-tv-activate` then:

1. checks the header, the checksum and the signature, and refuses a version that is already installed;
2. only then looks into the tarball: regular files and directories only, no absolute paths, `..` or control characters in names, at most 200 MB and 10000 entries, `index.html` at the top;
3. installs it as `/var/www/yomi-tv/releases/<version>/` (root:root, files 0644, directories 0755, with the install time so Caddy's ETags change) and switches `current` atomically;
4. fetches `https://tv-app.yomi.watch/` from Caddy on 127.0.0.1 and compares it with the release's `index.html`; if it does not match within 10 s it switches back and exits non-zero;
5. keeps the 5 newest releases plus the one that was live before.

Manual deploys and rollbacks run from a yomi-tv checkout with its `scripts/deploy-tv.sh` (`--build`, `--list`, `--switch <version>`; see yomi-tv's `docs/operations.md`). It logs in as `deploy-tv` with `~/.ssh/yomi-tv-manual-deploy`, signs with `~/.ssh/yomi-connect-release`, and for `--list` and `--switch` logs in as the admin and runs `sudo yomi-tv-activate`. The archive and header format is defined here by `tv-activate.sh`; a change to it needs yomi-tv too (its tests pack with a copy in `deploy/test/tv_pack.sh`). Nothing needs restarting: Caddy follows the symlink.

Caching: `/` and `/index.html` get `Cache-Control: no-cache`, `/assets/` (Vite's hashed names) `public, max-age=31536000, immutable`. There is no fallback to `index.html`. The site deliberately has no Content-Security-Policy (the app talks to any home server) and no `X-Frame-Options` (the TV platform may embed it).

The same downgrade limitation as for Connect applies.

## DNS

At the registrar (mijn.host), in `yomi.watch`: A and AAAA records for `connect`, `ns1` and `tv-app` (the primary) and `ns2` (the secondary). The domain `yomi.direct` has `ns1.yomi.watch` and `ns2.yomi.watch` as its name servers and no records of its own at the registrar; no glue is needed, since both names lie outside `yomi.direct`.

PowerDNS holds the zone `yomi.direct` (kind primary, `SOA-EDIT-API=DEFAULT`, so every API change bumps the serial and NOTIFYs the secondary). Yomi Connect only changes two A records per server, `<id>.yomi.direct` and `lan.<id>.yomi.direct` (`REPLACE`, TTL 60), and the TXT values on `_acme-challenge.<id>.yomi.direct` (added and removed one by one, TTL 60). After every TXT change it asks PowerDNS for an immediate NOTIFY, so the secondary has ACME challenges within seconds; a failed NOTIFY is only logged. DNS errors are logged with the operation, the server id and PowerDNS's status and message, never the API key.

The secondary runs NSD (`deploy/setup-secondary.sh`): it transfers the zone with the TSIG key, follows the primary's NOTIFYs and serves no transfers itself. Zone transfers from the primary always require the TSIG key.

The unit tests use an in-memory fake of the PowerDNS API. Against a real PowerDNS:

```sh
docker run -d --rm -p 8081:8081 -e PDNS_AUTH_API_KEY=test powerdns/pdns-auth-49
YOMI_TEST_PDNS_URL=http://127.0.0.1:8081 YOMI_TEST_PDNS_KEY=test go test ./internal/dns -run Integration -v
```

### Public Suffix List

**Still to do before launch.** Request that `yomi.direct` be added to the [Public Suffix List](https://publicsuffix.org/submit/) (a pull request on `public_suffix_list.dat`, private section), with a `_psl.yomi.direct` TXT record as proof that must stay in place: set `PSL_TXT` in `deploy/vps.env` and run setup again. Base the request on isolation (every name under `yomi.direct` belongs to a different, untrusted owner), not on the rate limit: the maintainers turn down requests made only for Let's Encrypt's limits. Until it is listed, all servers share Let's Encrypt's limit of about 50 new certificates per week for `yomi.direct`. Never rely on the entry for security: old TV browsers ship old copies of the list.

## Setup

Everything lives in `deploy/`:

| File | Purpose |
|---|---|
| `setup-vps.sh` + `vps.env.example` | Setup of the primary; safe to re-run (only rewrites files whose content changed) |
| `setup-secondary.sh` + `secondary.env.example` | Setup of the secondary (NSD) |
| `remote-setup.sh` | Runs either setup on its machine from this checkout |
| `activate.sh`, `tv-activate.sh` | Installed as `yomi-connect-activate` and `yomi-tv-activate` (see above) |
| `backup.sh`, `watchdog.sh` | Daily backup; restart a service that stops answering |
| `deploy.sh` | Manual Connect deploys from the Mac (the TV app's is yomi-tv's `scripts/deploy-tv.sh`) |
| `files/` | systemd units and timers, Caddyfile and PowerDNS templates, sshd/fail2ban/unattended-upgrades config |
| `test/` | Script tests: `deploy/test/run.sh` (shellcheck plus all `*_test.sh`; uses Docker on macOS, runs in CI). With Docker also `smoke_container.sh`, `smoke_secondary.sh` and `e2e_systemd.sh` |

`deploy/remote-setup.sh` checks `deploy/vps.env`, copies `deploy/` (without the tests and other `*.env` files) into a fresh `~/yomi-connect-deploy` on the VPS and runs the setup there over `ssh -t`, so it can ask questions. It logs in as `ADMIN_USER` at `VPS_IPV4` (on a fresh machine: `--user root`; after that root can no longer log in). `--secondary` does the same for the secondary with `deploy/secondary.env`. `setup-vps.sh --check --config deploy/vps.env` only validates the file. sshd allows 4 authentication attempts, so use `IdentitiesOnly yes` if your SSH agent holds many keys.

What `setup-vps.sh` sets up:

- The admin user with your key and sudo (with a password).
- Unattended upgrades (Debian security and point releases, PowerDNS and Caddy repositories; automatic reboot at 04:30 when needed, the secondary at 05:30), fail2ban for SSH, ufw allowing only SSH, 53, 80 and 443.
- A per-source rate limit on port 53 (hashlimit in `/etc/ufw/before.rules` and `before6.rules`): `DNS_RATELIMIT_QPS` (50) UDP queries per second per address (IPv6 per /64), new TCP connections at a fifth of it. Loopback and the secondary are exempt.
- journald keeps logs for at most 30 days.
- SSH hardening (`/etc/ssh/sshd_config.d/10-yomi-hardening.conf`: keys only, no root login, `AllowUsers` the admin, `deploy` and `deploy-tv`), only after you confirm in a second terminal that `ssh -t <admin>@<ip> 'sudo -v && echo OK'` works; the config is checked with `sshd -t` before the reload.
- PowerDNS: `/var/lib/powerdns/pdns.sqlite3`, config `/etc/powerdns/pdns.d/yomi.conf`, the zone with NS records for both name servers and the `_psl` TXT once `PSL_TXT` is set. PowerDNS only gets scrypt hashes of its API key and web server password; the plain API key lives only in `/etc/yomi-connect/env`. TCP is limited to 512 connections, 4 per client and 20 s per connection. There is no response rate limiting beyond the firewall; put dnsdist in front if abuse ever becomes a problem.
- Caddy (`/etc/caddy/Caddyfile`): compression, security headers, a JSON access log in the journal (never `/v1/pair/{token}`, `/p/*` or `/remember*`), `/healthz` 404 from outside, the admin API on the unix socket `/run/caddy/admin.sock`, and the TV app site.
- The `yomi-connect` user, `/etc/yomi-connect/env` (root only) and a sandboxed unit: it may only bind its listen port and only talk to localhost and public addresses (the reachability and proof checks dial servers on the internet), never private, link-local, CGNAT or multicast networks. The backup and watchdog timers are sandboxed too.
- The `deploy` and `deploy-tv` users and the signers files (see [Releases and deploys](#releases-and-deploys) and [TV app](#tv-app)).

Generated secrets (TSIG secret, PowerDNS's web server password and the hashes) are kept in `/etc/yomi-connect/secrets` and reused; the TSIG secret for `secondary.env` is there too (`sudo grep TSIG_SECRET /etc/yomi-connect/secrets`). At the end setup prints the DNS records, the GitHub settings and a checklist.

### Configuration of the service

`setup-vps.sh` writes these environment variables to `/etc/yomi-connect/env`:

| Variable | Default | Meaning |
|---|---|---|
| `YOMI_CONNECT_ADDR` | `:8080` | Listen address (on the VPS `127.0.0.1:8080`) |
| `YOMI_CONNECT_DB` | `yomi-connect.db` | SQLite database |
| `YOMI_CONNECT_ZONE` | `yomi.direct` | Zone of the server names |
| `YOMI_CONNECT_ORIGINS` | `*` | CORS origins for the TV endpoints, comma-separated |
| `YOMI_CONNECT_TRUSTED_PROXIES` | `127.0.0.0/8,::1/128` | CIDRs of proxies whose `X-Forwarded-For` is trusted |
| `YOMI_DNS` | `memory` | `powerdns`, or `memory` for development (records only in memory) |
| `POWERDNS_URL` | `http://127.0.0.1:8081` | PowerDNS HTTP API |
| `POWERDNS_API_KEY` | | Required with `powerdns` |
| `POWERDNS_SERVER_ID` | `localhost` | PowerDNS server id in the API path |
| `TMDB_KEY` | | TMDB key that servers fetch via `/v1/config` |

The version is set at build time with `-ldflags "-X main.version=v1.2.3"` (default `dev`); it is logged at startup, reported by `/healthz` and printed by `yomi-connect -version`.
