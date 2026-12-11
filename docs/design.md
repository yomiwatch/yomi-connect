# Yomi Connect: design decisions

Why Yomi Connect is built the way it is. What it does is in [api.md](api.md), how it runs in [operations.md](operations.md). Update this file when one of these decisions changes.

## Scope

Yomi Connect pairs TVs with Yomi servers and gives every server a name with a valid certificate. **No video, and nothing about viewers, ever passes through it.** It stores per server only a public key, its address and a few check results.

## Server names

- **Every server gets `<id>.yomi.direct` and `lan.<id>.yomi.direct`.** A real name lets the server get a Let's Encrypt certificate through DNS-01, so TVs and browsers talk HTTPS to a box on the home network without warnings. `lan.<id>` always points at the private address, so a TV at home tries it first; `<id>` points at the public address while internet access is on and verified.
- **A domain of its own (`yomi.direct`), not a subdomain of `yomi.watch`.** Blocklists often act on a whole registrable domain. Abuse of one server name must never take down the website, `connect.yomi.watch` or its mail. For the same reason `yomi.direct` belongs on the Public Suffix List: every name under it has a different, untrusted owner. It also gives every server its own Let's Encrypt rate limit.
- **Ids** are 10 characters from `abcdefghijkmnpqrstuvwxyz23456789` (no `l`, `o`, `0`, `1`), random. **Pairing codes** are 6 characters from `ABCDEFGHJKMNPQRSTUVWXYZ23456789`, shown as `K7P 4QX`, valid for 10 minutes and usable once: easy to type with a remote, too short to guess within the rate limits.
- **The public address comes from the request, never from the body.** A server cannot point its name at someone else's machine. And a name with a valid certificate on any public IP would be free dynamic DNS for phishing, so the public A record is only written after Connect has dialled that address and the server has proven, with its registered key over a fresh nonce, that it is this Yomi server. The check is repeated daily. A server without a LAN (on a VPS) has only the public name, and only while it is verified. Custom URLs go through the same proof before the pages trust them.
- **The operator can block a server** (`yomi-connect block`): its names go at once and its key cannot register again. Inactive servers (90 days without a signed request) lose their records but keep their row, so a returning server keeps its name.

## Trust between server and Connect

- **Ed25519 request signatures, no accounts or passwords.** A server generates its own key pair and registers the public key; every later request is signed over the id, method, path, time, a nonce and the body hash. The nonce makes replays useless. Maximum clock skew is 5 minutes; the client reports its clock offset so yomi-server can explain a failure.
- **Pairing codes can be bound to the TV.** The TV sends only the hash of a secret; the server that claims the code requires the secret itself, so a code read off the screen by someone else is useless. Connect never sees the secret.
- **Errors carry a stable `code`** (the `protocol.Code*` constants) so clients translate them; the English `error` text is only for logs.
- **API level with a minimum.** A server sends `X-Yomi-Api-Level` (outside the signature; missing = 1). Connect has a minimum level and answers 426 `server_too_old` below it, so yomi-server can tell its owner to update. The rule: the minimum server API level may only be raised to level L when the newest server release below L is at least 12 months old. Announce the raise first in versions.json (`connect.planned` with `from`) at least 3 months ahead; ship the raised constant only on or after `from`. A change that breaks servers below some level is only allowed together with raising the minimum above that level.
- **Rate limits everywhere**, per IP (IPv6 per /64 and /48) and in total, because pairing codes and registration are open to anyone.

## The pages

`connect.yomi.watch` serves three small pages (pair a TV from its QR code, go to your server, remember a server). The list of servers lives only in the visitor's browser (`localStorage`), and the server's name travels in the URL fragment, so Connect never learns who uses which server. A strict CSP, no third-party requests, no access logs for these pages. A server is only added to that list after the visitor confirms it, so a link from a stranger's server cannot sneak to the top. `/` and `/p/<code>` are stable URLs: the website and the TV's QR code point at them.

## Running it

- **One VPS without Docker**: Caddy and PowerDNS from their own Debian repositories, Connect as a static Go binary under a sandboxed systemd unit. Fewer moving parts, and every part is updated by unattended-upgrades.
- **Own DNS with PowerDNS** (SQLite backend, HTTP API). Hosted DNS limits records per zone (Cloudflare's free plan: 200), which a public product outgrows; CoreDNS has no write API; writing a DNS server ourselves is a correctness and abuse risk. Connect only ever changes rrsets through the API on localhost.
- **An own secondary name server** (NSD on a second VPS at another location), fed by AXFR and NOTIFY with TSIG, so names keep resolving while the primary reboots or is down.
- **Releases are signed.** GitHub Actions builds, signs (a separate environment) and deploys over SSH to a user that can only run the activate command, which accepts only binaries signed by a listed key and rolls back when `/healthz` fails. A stolen deploy key alone cannot install code. The TV app, on the website's VPS since December 2026, is deployed the same way.
- **Backups** are encrypted with age on the VPS and pulled from elsewhere; the VPS holds no credentials for off-site storage.

## Not done on purpose

- High availability of the API itself (one VPS; DNS is redundant, the API is not).
- DNSSEC (possible later with PowerDNS).
- Monitoring dashboards; the watchdog restarts services that stop answering.
- Hosting by others: Connect is run by Yomi only, so the code supports one DNS provider and one deployment.
