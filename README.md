# yomi-connect

Yomi Connect: the Yomi pairing service (Go). It pairs a TV with a server using a code and gives every server its own address `<id>.s.yomi.watch` with a valid certificate. **No video ever passes through this service**: it only manages pairing codes, DNS records (A records pointing to private IPv4 addresses) and ACME DNS-01 challenges.

- Design (central document): [yomi-server/docs/superpowers/specs/2026-11-21-yomi-design.md](https://github.com/yomiwatch/yomi-server/blob/main/docs/superpowers/specs/2026-11-21-yomi-design.md)
- Server: [yomi-server](https://github.com/yomiwatch/yomi-server)
- TV app: [yomi-tv](https://github.com/yomiwatch/yomi-tv)

## Routes

| Route | Caller | Purpose |
|---|---|---|
| `POST /v1/servers` | server | Register (public key); returns `id` and hostname |
| `PUT /v1/servers/{id}/address` | server (signed) | Set LAN IP and port, or a custom `https://` URL |
| `PUT /v1/servers/{id}/acme-challenge` | server (signed) | Set a DNS-01 challenge |
| `DELETE /v1/servers/{id}/acme-challenge` | server (signed) | Clear a DNS-01 challenge |
| `POST /v1/pair` | TV (CORS) | Request a pairing code (6 characters, valid for 10 minutes) |
| `GET /v1/pair/{token}` | TV (CORS) | Poll until the code is claimed; returns the server URL |
| `POST /v1/pair/claim` | server (signed) | Claim a pairing code (once) |
| `GET /v1/config` | server (signed) | Configuration, including the TMDB key |
| `GET /healthz` | deploy check, watchdog | `200 {"status":"ok","version":"<v>"}` when the database answers, else `503 {"status":"unavailable"}`; no rate limit, no CORS, no auth |

Signed requests use Ed25519 (`Authorization: Yomi-Sig id=...,ts=...,sig=...`, maximum clock skew 300 s).

## Errors

Errors are returned as JSON:

```json
{"error": "pairing code expired", "code": "pairing_code_expired"}
```

`error` is an English message for logs and developers. `code` is stable and machine-readable; clients should translate it for display rather than show `error`. The codes are exported as constants in the `protocol` package (`protocol.CodePairingCodeExpired`, ...).

| Code | Status | Constant | Meaning |
|---|---|---|---|
| `not_found` | 404 | `CodeNotFound` | Unknown route |
| `rate_limited` | 429 | `CodeRateLimited` | Too many requests (see limits); `Retry-After` is set |
| `invalid_json` | 400 | `CodeInvalidJSON` | Request body is not valid JSON |
| `request_too_large` | 413 | `CodeRequestTooLarge` | Request body larger than 64 KB |
| `unreadable_request` | 400 | `CodeUnreadableRequest` | Request body could not be read |
| `internal_error` | 500 | `CodeInternal` | Internal error |
| `id_allocation_failed` | 500 | `CodeIDAllocationFailed` | No free server id could be assigned |
| `invalid_signature` | 401 | `CodeInvalidSignature` | Missing, malformed or invalid signature, unknown server id, or clock skew too large |
| `forbidden` | 403 | `CodeForbidden` | Validly signed, but for a different server's `{id}` |
| `invalid_public_key` | 400 | `CodeInvalidPublicKey` | Public key is not a base64url (unpadded) Ed25519 key |
| `invalid_address_request` | 400 | `CodeInvalidAddressRequest` | Give either `lanIP` + `port` or `customURL`, not both or neither |
| `invalid_custom_url` | 400 | `CodeInvalidCustomURL` | Custom URL is not `https://`, has userinfo/path/query/fragment, or is inside the Yomi zone |
| `invalid_lan_ip` | 400 | `CodeInvalidLANIP` | LAN IP is not a private IPv4 address (10/8, 172.16/12, 192.168/16) |
| `invalid_port` | 400 | `CodeInvalidPort` | Port is not between 1 and 65535 |
| `dns_failed` | 502 | `CodeDNSFailed` | The DNS provider could not set or delete the record |
| `invalid_challenge` | 400 | `CodeInvalidChallenge` | ACME challenge value is not 1–255 base64url characters |
| `too_many_challenges` | 409 | `CodeTooManyChallenges` | 4 TXT values are already set; clear old ones first |
| `too_many_pending_codes` | 503 | `CodeTooManyPendingCodes` | Too many open pairing codes; try again later (`Retry-After` is set) |
| `pairing_unknown` | 404 | `CodePairingUnknown` | Unknown poll token (or already fetched and past its window) |
| `pairing_code_unknown` | 404 | `CodePairingCodeUnknown` | Unknown or malformed pairing code |
| `pairing_code_expired` | 410 | `CodePairingCodeExpired` | Pairing code expired (returned by both claim and poll) |
| `pairing_code_claimed` | 409 | `CodePairingCodeClaimed` | Pairing code has already been used |
| `no_address` | 412 | `CodeNoAddress` | The server has no address yet; call `PUT /v1/servers/{id}/address` first |

### Status codes per endpoint

`POST /v1/pair` (request a pairing code):

| Status | Meaning |
|---|---|
| 201 | Code, `pollToken` and expiry time |
| 429 | Too many requests from this IP (30 per hour) |
| 503 | Too many open pairing codes (at most 10,000 at a time); try again later |

`GET /v1/pair/{token}` (polled by the TV):

| Status | Meaning |
|---|---|
| 202 | Not claimed yet (`{}`) |
| 200 | Claimed; `{"serverURL": ...}` with the server's address at the time of the claim. After the first successful poll this stays retrievable for about a minute, then 404 |
| 410 | Code expired (10 minutes) without a claim |
| 404 | Unknown token (or already fetched and past that minute) |
| 429 | Too many polls from this IP (120 per minute) |

`POST /v1/pair/claim` (claimed by the server):

| Status | Meaning |
|---|---|
| 204 | Paired |
| 404 | Unknown or malformed code |
| 409 | Code has already been used |
| 410 | Code expired |
| 412 | The server has no address yet; call `PUT /v1/servers/{id}/address` first |
| 429 | Too many attempts (see limits) |

### Limits

- Registration: 5 per hour per IP.
- Claiming: 10 per minute per server and per IP (IPv6 per /64). Failed claims (unknown or malformed code): 20 per hour per server and 20 per hour per IP (IPv6 per /48); after that 429 until the hour is up. Across all servers combined at most 3000 failed claims per hour; above that the service refuses all claims (429) until the window ends.
- Changing the address (`PUT /v1/servers/{id}/address`): 20 per hour per server (429). If the LAN IP stays the same, DNS is not called (a new port is still stored).
- ACME (`PUT`/`DELETE /v1/servers/{id}/acme-challenge`): 20 per hour per server. At most 4 distinct TXT values at a time on `_acme-challenge.<id>.<zone>`; a fifth returns 409 (clear old values first). Setting the same value again does not create a second record.

## Configuration

Everything is configured via environment variables.

| Variable | Default | Meaning |
|---|---|---|
| `YOMI_CONNECT_ADDR` | `:8080` | Listen address |
| `YOMI_CONNECT_DB` | `yomi-connect.db` | Path to the SQLite database (`/data/yomi-connect.db` in Docker) |
| `YOMI_CONNECT_ZONE` | `s.yomi.watch` | DNS zone under which server addresses are created |
| `YOMI_CONNECT_ORIGINS` | `*` | CORS origins for the TV endpoints, comma-separated |
| `YOMI_CONNECT_TRUSTED_PROXIES` | `127.0.0.0/8,::1/128` | CIDRs of proxies whose `X-Forwarded-For` is trusted |
| `YOMI_DNS` | `memory` | `powerdns`, `cloudflare` or `memory` (development only) |
| `POWERDNS_URL` | `http://127.0.0.1:8081` | Base URL of the PowerDNS HTTP API |
| `POWERDNS_API_KEY` | | Required with `powerdns` (PowerDNS `api-key`) |
| `POWERDNS_SERVER_ID` | `localhost` | PowerDNS server id in the API path |
| `CLOUDFLARE_API_TOKEN` | | Required with `cloudflare` |
| `CLOUDFLARE_ZONE_ID` | | Required with `cloudflare` |
| `TMDB_KEY` | | TMDB key that servers fetch via `/v1/config` |

If a required key, token or zone ID is missing for the chosen provider, the service exits with a clear message.

The version is set at build time with `go build -ldflags "-X main.version=v1.2.3" ./cmd/yomi-connect` (default `dev`); it is logged at startup, reported by `/healthz` and printed by `yomi-connect -version`.

## Running locally

```sh
go test ./...
YOMI_DNS=memory go run ./cmd/yomi-connect
curl -s -X POST localhost:8080/v1/pair
```

With `YOMI_DNS=memory`, DNS records are only kept in memory.

## Deployment

Yomi Connect runs natively on one Debian 12 or 13 VPS, without Docker:

| Part | Installed from | Listens on |
|---|---|---|
| Caddy (TLS for `connect.yomi.watch`, reverse proxy) | Caddy's apt repository | 80, 443 (tcp + udp) |
| yomi-connect (static binary under systemd, hardened unit) | GitHub release, `/opt/yomi-connect/releases/<version>/` | 127.0.0.1:8080 |
| PowerDNS Authoritative **4.9 or newer** (SQLite backend, authoritative for `s.yomi.watch`) | `repo.powerdns.com` (`auth-49` series, pinned in `/etc/apt/preferences.d/yomi-powerdns`); Debian 12's own 4.7 is too old for the API's rrset filtering | 53 (tcp + udp); API on 127.0.0.1:8081 |

Everything lives in `deploy/`:

| File | Purpose |
|---|---|
| `setup-vps.sh` + `vps.env.example` | One-time (and re-runnable) server setup |
| `activate.sh` | Installed as `/usr/local/sbin/yomi-connect-activate`: verifies, installs and activates a release; rolls back if `/healthz` fails |
| `backup.sh`, `watchdog.sh` | Daily database backup; restart a service that stops answering |
| `deploy.sh` | Manual deploy from a Mac (emergencies) |
| `files/` | systemd units and timers, Caddyfile and PowerDNS templates, sshd/fail2ban/unattended-upgrades config |
| `test/` | Script tests (`deploy/test/run.sh`; uses Docker on macOS, runs in CI). Optional, with Docker: `smoke_container.sh` (setup in Debian 12/13 containers, PowerDNS DNS/API/TSIG checks) and `e2e_systemd.sh` (full setup with systemd, deploys over SSH, rollback, watchdog, backup) |

The `Dockerfile` in the repository root is for local use only.

### 1. Set up the VPS

On your Mac, create the deploy key that GitHub Actions will use (it can only activate releases):

```sh
ssh-keygen -t ed25519 -N '' -C yomi-connect-deploy -f ~/.ssh/yomi-connect-deploy
```

Fill in the configuration (`deploy/vps.env` is ignored by git):

```sh
cp deploy/vps.env.example deploy/vps.env
$EDITOR deploy/vps.env    # admin user + key, VPS_IPV4 (and VPS_IPV6), DEPLOY_SSH_KEY (~/.ssh/yomi-connect-deploy.pub), secondaries
```

Copy `deploy/` to the fresh VPS and run the setup as root, with `-t` so it can ask questions:

```sh
scp -r deploy root@203.0.113.10:yomi-connect-deploy
ssh -t root@203.0.113.10 bash yomi-connect-deploy/setup-vps.sh
```

After the first run root can no longer log in over SSH. Re-run as the admin (after changing `vps.env`, or to finish a skipped step):

```sh
scp -r deploy admin@203.0.113.10:yomi-connect-deploy
ssh -t admin@203.0.113.10 sudo bash yomi-connect-deploy/setup-vps.sh
```

sshd allows 4 authentication attempts (`MaxAuthTries 4`). If your SSH agent holds many keys, log in with `-o IdentitiesOnly=yes -i ~/.ssh/<your key>` (or `IdentitiesOnly yes` in `~/.ssh/config`) so the right key is offered first.

`setup-vps.sh --check` only validates `vps.env`. The script refuses to run on anything but Debian 12/13 or as non-root, and it is safe to re-run after changing `vps.env` (it only rewrites files whose content changed). What it does:

- Creates the admin user with your key and sudo (`ADMIN_SUDO=nopasswd`, or `password` to be asked for one).
- Unattended upgrades (Debian security and point releases, PowerDNS and Caddy repositories; automatic reboot at `AUTO_REBOOT_TIME` when an update needs one: by default 04:30 if a secondary is configured and never without one, because a reboot takes this name server offline for a few minutes), fail2ban for SSH (journal backend), ufw allowing only SSH, 53, 80 and 443 (SSH is allowed before the firewall is enabled, including the port of the current session).
- SSH hardening (`/etc/ssh/sshd_config.d/10-yomi-hardening.conf`: keys only, no root login): only after checking that your key is installed and the admin can sudo, and after you confirm in a second terminal that `ssh <admin>@<ip> sudo -n true && echo OK` works (with `ADMIN_SUDO=password`: `ssh -t <admin>@<ip> 'sudo -v && echo OK'`). The new config is checked with `sshd -t` (and rolled back if it fails) before sshd is reloaded; the current session stays open. Answering anything but `yes` skips this step; re-run later.
- PowerDNS: SQLite database `/var/lib/powerdns/pdns.sqlite3`, config `/etc/powerdns/pdns.d/yomi.conf`, API key generated once, zone `s.yomi.watch` (kind primary, `SOA-EDIT-API=DEFAULT`, NS records for this VPS and the secondaries, `_psl` TXT if `PSL_TXT` is set). Zone transfers (AXFR) always require the TSIG key, from any address (`allow-axfr-ips` stays empty); only addresses listed in `AXFR_ALLOW_UNSIGNED_IPS`, meant for a secondary provider without TSIG support, may transfer without it. NOTIFY goes to the NS names and `SECONDARY_NOTIFY_IPS` (default: the plain addresses in `SECONDARY_AXFR_IPS`). PowerDNS has no response rate limiting; put dnsdist in front if abuse ever becomes a problem.
- Caddy with `/etc/caddy/Caddyfile` (compression, security headers, JSON access log in the journal: `journalctl -u caddy`; the TV's `GET /v1/pair/{token}` polls are not logged, since the token gives access to the pairing result).
- The `yomi-connect` system user, `/etc/yomi-connect/env` (root only, read by systemd), the systemd unit, and the backup and watchdog timers.
- A `deploy` user whose key may only run `sudo /usr/local/sbin/yomi-connect-activate` (forced command + `restrict` in `authorized_keys`; sudoers allows exactly that command without arguments).

Generated secrets (PowerDNS API key, TSIG secret if `TSIG_SECRET` is empty) are kept in `/etc/yomi-connect/secrets` and reused, and passed to tools via files or stdin rather than command-line arguments; a generated TSIG secret is printed once. At the end the script prints the DNS records, the secondary and GitHub settings below, and a verification checklist.

### 2. DNS at the registrar

In the `yomi.watch` zone at the registrar (mijn.host), with the VPS address:

| Name | Type | Value |
|---|---|---|
| `connect.yomi.watch` | A (and AAAA) | VPS |
| `ns1.yomi.watch` | A (and AAAA) | VPS |
| `s.yomi.watch` | NS | `ns1.yomi.watch` |
| `s.yomi.watch` | NS | each secondary's name server (e.g. `ns2.he.net`) |

`ns1.yomi.watch` lies outside `s.yomi.watch`, so its plain A record in `yomi.watch` is all the "glue" needed.

### 3. Secondary DNS (optional, recommended)

Any service that does AXFR + NOTIFY with TSIG works (Hurricane Electric, BuddyNS, ClouDNS, a second server of your own). Add `s.yomi.watch` there as a secondary zone with this VPS as primary and the TSIG key (`TSIG_KEY_NAME`, `TSIG_ALGORITHM`, secret), and put its name servers in `SECONDARY_NS`, its transfer addresses in `SECONDARY_AXFR_IPS` and (if different) its NOTIFY addresses in `SECONDARY_NOTIFY_IPS`. Re-run `setup-vps.sh`.

### 4. GitHub

In the repository settings:

- Environment `production` with the secrets below. Protect it: add required reviewers, or at least a deployment tag rule that only allows tags matching `v*` (Settings, Environments, production, Deployment branches and tags), so that a workflow on another branch cannot use the deploy key.
  - `VPS_SSH_KEY`: the private deploy key (`cat ~/.ssh/yomi-connect-deploy`),
  - `VPS_KNOWN_HOSTS`: the host key lines printed by `setup-vps.sh` (pins the VPS's SSH host key).
- Variables: `VPS_HOST` (the VPS IPv4 address; it must be the IP, not a host name, because `VPS_KNOWN_HOSTS` pins the host key for that address), `VPS_ARCH` (`amd64` or `arm64`, default `amd64`), `VPS_SSH_PORT` (only if not 22).

### 5. Releases and deploys

Publishing a GitHub release (tag `v1.2.3`; the format `v?MAJOR.MINOR.PATCH[-suffix]` is enforced) runs `.github/workflows/release.yml`: tests, a static `linux/<VPS_ARCH>` build with the version embedded (`-ldflags "-X main.version=<tag>"`), the binary and its `.sha256` attached to the release, and then the deploy job in the `production` environment. Prereleases are built but not deployed; promoting a prerelease to a release builds and deploys it. It streams `"<version> <sha256>"` plus the binary over SSH to the deploy user. `yomi-connect-activate` then:

1. checks the header, the checksum and that `yomi-connect -version` reports the same version;
2. installs it as `/opt/yomi-connect/releases/<version>/yomi-connect` and switches the `current` symlink;
3. restarts the service and waits up to 30 s for `GET /healthz` to return 200 with the new version;
4. on failure switches back to the previous release, restarts it and exits non-zero (the workflow fails, with the service log in its output);
5. keeps the last 5 releases.

Manual deploy from a checkout (runs vet and tests, builds and uses the same activate command):

```sh
deploy/deploy.sh --host 203.0.113.10 [--version v1.2.3] [--arch arm64] [--identity ~/.ssh/yomi-connect-deploy]
```

On the VPS, `sudo yomi-connect-activate --list` lists the installed releases and `sudo yomi-connect-activate --switch v1.2.2` rolls back to one of them.

### 6. Verify

```sh
dig +norecurse @203.0.113.10 s.yomi.watch SOA    # "aa" flag, serial
dig +norecurse @ns2.he.net s.yomi.watch SOA      # each secondary: same serial
dig +trace s.yomi.watch NS                       # delegation from yomi.watch
curl -fsS https://connect.yomi.watch/healthz     # {"status":"ok","version":"v1.2.3"}
ssh admin@203.0.113.10 'sudo systemctl status yomi-connect pdns caddy; sudo ufw status; sudo fail2ban-client status sshd; systemctl list-timers "yomi-connect-*"'
```

Then pair a TV from yomi-server with the "Automatic" address option.

### Operations

- Logs: `journalctl -u yomi-connect`, `-u pdns`, `-u caddy`, `-u yomi-connect-watchdog`, `-t yomi-connect-activate`.
- Watchdog (every minute): `curl 127.0.0.1:8080/healthz` and `dig @127.0.0.1 s.yomi.watch SOA`; after 3 consecutive failures it restarts that service. Services stopped on purpose (`systemctl stop`) are left alone, and yomi-connect is not checked during a deploy.
- Backups (daily around 03:30): `sqlite3 .backup` of `/var/lib/yomi-connect/yomi-connect.db` and `/var/lib/powerdns/pdns.sqlite3`, checked with `PRAGMA integrity_check`, gzipped into `/var/backups/yomi-connect/<YYYY-MM-DD>/`, 14 days kept (`BACKUP_DIR`, `BACKUP_KEEP_DAYS`). They are on the same disk: copy them elsewhere regularly, e.g. `rsync -a --rsync-path='sudo rsync' admin@203.0.113.10:/var/backups/yomi-connect/ ./yomi-backups/` (the backups are root-only). The PowerDNS backup contains the TSIG secret (and both contain all server records), so keep off-site copies private. Restore: stop the service (`yomi-connect` or `pdns`), remove stale `-wal` and `-shm` files next to the database, `gunzip -c` the backup over the database, `chown` it to `yomi-connect` or `pdns`, start the service.
- Changing settings: edit `vps.env` and re-run `setup-vps.sh` as the admin (see step 1) (TMDB key, secondaries, PSL record, backups).

## Setting up the DNS provider

### PowerDNS (recommended)

Yomi Connect is the authoritative source for `s.yomi.watch` through PowerDNS Authoritative and its HTTP API (on the VPS this is set up by the deployment scripts). Requirements:

- The API is enabled and only reachable locally: `api=yes`, `api-key=<secret>`, `webserver-address=127.0.0.1`, `webserver-port=8081`.
- The zone exists before Yomi Connect starts: `s.yomi.watch.`, kind `Master`, with SOA and NS records, and the zone metadata `SOA-EDIT-API` set to `DEFAULT` so every API change bumps the SOA serial and secondaries get a NOTIFY.
- PowerDNS Authoritative 4.8 or newer (Yomi Connect uses the API's rrset filtering); the VPS setup installs 4.9 from the official PowerDNS repository.
- Set `YOMI_DNS=powerdns` and `POWERDNS_API_KEY`; `POWERDNS_URL` and `POWERDNS_SERVER_ID` default to `http://127.0.0.1:8081` and `localhost`.

Yomi Connect only changes rrsets of the zone set in `YOMI_CONNECT_ZONE`: one A record per server (`REPLACE`, TTL 60) and TXT records on `_acme-challenge.<id>.<zone>` (values added and removed one by one, TTL 60; the rrset is deleted when the last value goes). After every TXT change Yomi Connect asks PowerDNS to send a NOTIFY to the secondaries immediately, so they pick up ACME challenges within seconds; a failed NOTIFY is logged as a warning and does not fail the request (secondaries then catch up at the SOA refresh). DNS provider errors are logged with the operation, the server id and PowerDNS's status and message (never the API key). The API client does not follow redirects, so the API key is never sent elsewhere.

The unit tests use an in-memory fake of the API. To also test against a real PowerDNS:

```sh
docker run -d --rm -p 8081:8081 -e PDNS_AUTH_API_KEY=test powerdns/pdns-auth-49
YOMI_TEST_PDNS_URL=http://127.0.0.1:8081 YOMI_TEST_PDNS_KEY=test go test ./internal/dns -run Integration -v
```

The test creates and removes its own throwaway zone; without the variables it is skipped.

### Cloudflare (alternative)

Note that Cloudflare limits the number of records per zone (200 on the free plan), which a public deployment outgrows. Create an API token with the permission Zone, DNS, Edit for the zone of `s.yomi.watch` and set `CLOUDFLARE_API_TOKEN`; the zone ID is on the zone's overview page (`CLOUDFLARE_ZONE_ID`). Set `YOMI_DNS=cloudflare`.

### Other providers

Implement `dns.Provider` in a new file in `internal/dns` and add its name to `loadConfig` and `newProvider` in `cmd/yomi-connect`.

## Public Suffix List

Because all servers live under `s.yomi.watch`, request that `s.yomi.watch` be added to the [Public Suffix List](https://publicsuffix.org/submit/) (pull request on `public_suffix_list.dat` in the private section, with a `_psl.s.yomi.watch` TXT record as proof). Then servers do not share cookies and certificate rate limits count per server.

## Client package

`github.com/yomiwatch/yomi-connect/client` is the Go package that `yomi-server` uses: `client.New(baseURL, privateKey, id)` with `Register`, `SetAddress`, `SetCustomURL`, `SetChallenge`, `ClearChallenge`, `ClaimPairing` and `Config`. Error responses are returned as `*client.Error{Status, Code, Message}`; compare `Code` with the `protocol.Code*` constants. The shared types and signing live in `protocol`.
