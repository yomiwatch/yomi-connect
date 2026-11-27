# yomi-connect

Yomi Connect: the Yomi pairing service (Go). It pairs a TV with a server using a code and gives every server its own address `<id>.yomi.direct` with a valid certificate. **No video ever passes through this service**: it only manages pairing codes, DNS records (two A records per server: `lan.<id>.yomi.direct` always points to the server's private IPv4 address, and `<id>.yomi.direct` to its public IPv4 address while internet access is on and verified, otherwise to the same private address) and ACME DNS-01 challenges. The public address is the source address of the server's own signed update, never a value the server names, and it is only published after Yomi Connect has checked that this Yomi server answers there ([Public addresses and abuse](#public-addresses-and-abuse)). Nothing is stored about viewers.

Abuse of a name under `yomi.direct` (phishing, malware): report it to **abuse@yomi.watch**. The operator can block a server at once ([Operations](#operations)).

- Design (central document): [yomi-server/docs/superpowers/specs/2026-11-21-yomi-design.md](https://github.com/yomiwatch/yomi-server/blob/main/docs/superpowers/specs/2026-11-21-yomi-design.md)
- Server: [yomi-server](https://github.com/yomiwatch/yomi-server)
- TV app: [yomi-tv](https://github.com/yomiwatch/yomi-tv)

## Routes

| Route | Caller | Purpose |
|---|---|---|
| `POST /v1/servers` | server | Register (public key); returns `id` and hostname |
| `PUT /v1/servers/{id}/address` | server (signed) | Set LAN IP and port (optionally with internet access: `publicPort`), or a custom `https://` URL |
| `PUT /v1/servers/{id}/acme-challenge` | server (signed) | Set a DNS-01 challenge |
| `DELETE /v1/servers/{id}/acme-challenge` | server (signed) | Clear a DNS-01 challenge |
| `POST /v1/servers/{id}/reachability` | server (signed) | Connect back to the server's public IPv4 address on a port and report what answered |
| `POST /v1/pair` | TV (CORS) | Request a pairing code (6 characters, valid for 10 minutes) |
| `GET /v1/pair/{token}` | TV (CORS) | Poll until the code is claimed; returns the server URL and its LAN URL |
| `POST /v1/pair/claim` | server (signed) | Claim a pairing code (once) |
| `GET /v1/config` | server (signed) | Configuration, including the TMDB key |
| `GET /` | browser | 302 to `/go` ([Pages](#pages); **stable URL**) |
| `GET /go` | browser | Entry page: go to your own server ([Pages](#pages)) |
| `GET /p/{code}` | browser (TV QR code) | Pair page for the code (lower case, spaces and one dash accepted); an invalid code gives a 404 page ([Pages](#pages); **stable URL**) |
| `GET /remember?server=<origin>&back=<url>` | browser (from a Yomi server) | Remember pass: remembers a known server in this browser and goes back to `back`; anything else gives a 400 page ([Pages](#pages)) |
| `GET /static/{file}` | browser | The pages' `yomi.css`, `servers.js`, `pages.js`, `mark.svg`, `logo.svg`, `favicon.svg` and `icon.png`. CSS, JS and SVG are minified at start-up (`internal/web/assets.go`). The pages link them by a name with a hash of the content (`yomi.<hash>.css`; `pages.js` imports `servers.<hash>.js`), sent with `Cache-Control: public, max-age=31536000, immutable`, so a release reaches every browser at once. The plain names (`/static/icon.png` for the Unraid template) keep working with `public, max-age=3600` |
| `GET /healthz` | deploy check, watchdog | `200 {"status":"ok","version":"<v>"}` when the database answers, else `503 {"status":"unavailable"}`; no rate limit, no CORS, no auth. On the VPS it is only reachable locally (Caddy answers 404) |

Signed requests use Ed25519: `Authorization: Yomi-Sig id=<id>,ts=<unix seconds>,nonce=<nonce>,sig=<signature>`, maximum clock skew 300 s. The nonce is 16–64 base64url characters, random and unique per request (`protocol.SignRequest` makes a fresh one); the signature is base64url (unpadded) over

```
Yomi-Sig-v2\n<id>\n<method>\n<path>\n<ts>\n<nonce>\n<hex sha256(body)>
```

The id binds the signature to one server; the service remembers accepted signatures per server for the skew window and rejects a replayed request with 401 `invalid_signature`. Each parameter may appear only once. This format replaced the earlier `id,ts,sig` one without a transition period: older clients get 401.

## Errors

Errors are returned as JSON:

```json
{"error": "pairing code expired", "code": "pairing_code_expired"}
```

`error` is an English message for logs and developers. `code` is stable and machine-readable; clients should translate it for display rather than show `error`. The codes are exported as constants in the `protocol` package (`protocol.CodePairingCodeExpired`, ...).

| Code | Status | Constant | Meaning |
|---|---|---|---|
| `not_found` | 404 | `CodeNotFound` | Unknown route |
| `method_not_allowed` | 405 | `CodeMethodNotAllowed` | The route does not support this method (e.g. `HEAD` on a poll); `Allow` is set |
| `rate_limited` | 429 | `CodeRateLimited` | Too many requests (see limits), including too many pending pairing codes from one IPv4 address or IPv6 /48; `Retry-After` is set |
| `invalid_json` | 400 | `CodeInvalidJSON` | Request body is not valid JSON |
| `request_too_large` | 413 | `CodeRequestTooLarge` | Request body larger than 64 KB |
| `unreadable_request` | 400 | `CodeUnreadableRequest` | Request body could not be read |
| `internal_error` | 500 | `CodeInternal` | Internal error |
| `id_allocation_failed` | 500 | `CodeIDAllocationFailed` | No free server id could be assigned |
| `invalid_signature` | 401 | `CodeInvalidSignature` | Missing, malformed or invalid signature, missing or malformed nonce, malformed or unknown server id (also a server removed as stale), a replayed request, or clock skew too large |
| `forbidden` | 403 | `CodeForbidden` | Validly signed, but for a different server's `{id}` |
| `invalid_public_key` | 400 | `CodeInvalidPublicKey` | Public key is not a base64url (unpadded) Ed25519 key, or is a small-order (weak) key |
| `public_key_taken` | 409 | `CodePublicKeyTaken` | A server with this public key is already registered; generate a new key pair |
| `invalid_address_request` | 400 | `CodeInvalidAddressRequest` | Give either `lanIP` + `port` or `customURL`, not both or neither; `publicPort` only with `lanIP` + `port` |
| `invalid_custom_url` | 400 | `CodeInvalidCustomURL` | Custom URL is not `https://`, has userinfo/path/query/fragment, has a non-ASCII or otherwise invalid host name, a port outside 1–65535 (or an empty port), is `localhost`/`*.localhost`, a loopback or unspecified IP, a host whose last label is numeric (browsers read it as IPv4), or is inside the Yomi zone. Accepted URLs are stored normalized (`https://host[:port]`, lower case, no trailing dot) |
| `invalid_lan_ip` | 400 | `CodeInvalidLANIP` | LAN IP is not a private IPv4 address (10/8, 172.16/12, 192.168/16) |
| `invalid_port` | 400 | `CodeInvalidPort` | Port (of an address or a reachability check) is not between 1 and 65535, or `publicPort` is not 0 (off) or between 1 and 65535 |
| `no_public_ip` | 400 | `CodeNoPublicIP` | `publicPort` was given, or a reachability check asked for, but the request did not come from a public IPv4 address (it came over IPv6, or from a private, loopback, link-local, CGNAT 100.64/10, unspecified, multicast, reserved or broadcast address) |
| `dns_failed` | 502 | `CodeDNSFailed` | The DNS provider could not set or delete the record |
| `invalid_secret_hash` | 400 | `CodeInvalidSecretHash` | `secretHash` when requesting a pairing code is not unpadded base64url of 32 bytes (43 characters; see `protocol.ValidSecretHash`) |
| `invalid_challenge` | 400 | `CodeInvalidChallenge` | ACME challenge value is not 1–255 base64url characters |
| `too_many_challenges` | 409 | `CodeTooManyChallenges` | 4 TXT values are already set; clear old ones first |
| `too_many_pending_codes` | 503 | `CodeTooManyPendingCodes` | Too many open pairing codes; try again later (`Retry-After` is set) |
| `pairing_unknown` | 404 | `CodePairingUnknown` | Unknown poll token (or already fetched and past its window) |
| `pairing_code_unknown` | 404 | `CodePairingCodeUnknown` | Unknown or malformed pairing code |
| `pairing_code_expired` | 410 | `CodePairingCodeExpired` | Pairing code expired (returned by both claim and poll) |
| `pairing_code_claimed` | 409 | `CodePairingCodeClaimed` | Pairing code has already been used |
| `no_address` | 412 | `CodeNoAddress` | The server has no address yet; call `PUT /v1/servers/{id}/address` first |
| `server_blocked` | 403 | `CodeServerBlocked` | The operator blocked this server for abuse (`yomi-connect block`); every signed request, pairing claims included, is refused and its names are gone. Only a request with a valid signature gets this code. Contact abuse@yomi.watch |

### Status codes per endpoint

`PUT /v1/servers/{id}/address` (set by the server):

The body is `{"lanIP": "192.168.2.6", "port": 8098}` (`protocol.AddressRequest`), optionally with `"publicPort": 8098` to turn internet access on, or `{"customURL": "https://media.example.com"}`. With a LAN address, `lan.<id>.<zone>` points at `lanIP`; `<id>.<zone>` points at the source IPv4 address of this request when `publicPort` is set and that address is verified (see below), otherwise at `lanIP`. The source address is the TCP peer, or the last `X-Forwarded-For` value only when the peer is a trusted proxy. Send the update over IPv4 (`client.PutAddress` does this when `publicPort` is set). Leaving `publicPort` out points `<id>.<zone>` back at the LAN IP. A custom URL deletes both A records. DNS is only called for a record whose IP changes, and for `lan.<id>.<zone>` when it was never written (servers registered before the LAN name get it on their first update). Updates without `publicPort` from older servers work as before.

| Status | Meaning |
|---|---|
| 200 | LAN address set; `{"hostname": "<id>.<zone>", "lanHostname": "lan.<id>.<zone>", "publicIP": "<ip>", "publicCheck": "ok"}` (`protocol.AddressResponse`; `publicIP` only while internet access is on and verified, `publicCheck` whenever `publicPort` is set). Older versions of Yomi Connect answered 204 without a body; `client.PutAddress` then returns the zero response |
| 204 | Custom URL set. Connect also checks it with the proof route (see [Custom URLs](#custom-urls)); the answer does not depend on the result |
| 400 | `invalid_json`, `invalid_address_request`, `invalid_custom_url`, `invalid_lan_ip`, `invalid_port` or `no_public_ip` |
| 401 | `invalid_signature` |
| 403 | `forbidden`: signed for a different server's `{id}`, or `server_blocked` |
| 429 | Too many updates (40 per hour per server) |
| 502 | `dns_failed`: nothing was stored; retry |

**Verifying the public address.** A name under the zone with a valid certificate on any public IP would be free dynamic DNS for phishing, so with `publicPort` Yomi Connect first checks that the public endpoint is this Yomi server: it connects to the request's source IPv4 address (as for the reachability check: never an address from the body, public IPv4 only, `protocol.ReachabilityTimeout` in total) on `publicPort`, requires a TLS certificate valid for `<id>.<zone>` (system roots), and sends `GET /api/v1/connect-proof?nonce=<random>` (`protocol.ProofPath`). The server answers `{"signature": "<base64url>"}` (`protocol.ProofResponse`): Ed25519 with the key it registered over `Yomi-Connect-Proof-v1\n<id>\n<nonce>` (`protocol.SignProof`; a prefix of its own, so it can never pass as a request signature). Until that succeeds, `<id>.<zone>` keeps pointing at the LAN IP and pairing gives the LAN port. `publicCheck` says how it went:

| `publicCheck` | Meaning |
|---|---|
| `ok` | Verified; `<id>.<zone>` points at `publicIP` |
| `refused` | The port is closed |
| `timeout` | Nothing answered (a filtered port, no public IPv4 address of its own, a VPN exit) |
| `no_tls` | Something answered, but no TLS handshake followed |
| `wrong_certificate` | The certificate is not valid for `<id>.<zone>` |
| `no_proof` | No proof, or a wrong signature: another device, or an older Yomi server without the proof route |
| `rate_limited` | Too many checks; checked again on a later update |

A verified address is kept on later updates; a new public IP or port is checked again, and a failure points the name back at the LAN IP. After a failed check of the same address, Yomi Connect waits 10 minutes before checking again (updates meanwhile report the last result). Once a day (checked hourly) every published public address is checked again, also for servers that stopped sending updates; a failure points the name back at the LAN IP until the server's next update passes. `client.PutAddress` waits as long as `CheckReachability` for such an update.

Compatibility: an older yomi-server has no proof route, so on this version of Yomi Connect it stays reachable on the home network only (`no_proof`; it sees no `publicIP`). A newer yomi-server on an older Yomi Connect gets its public address without a check and without `publicCheck`, as before. Rows from before this check that already published a public address are checked on the first daily run.
`POST /v1/servers/{id}/reachability` (asked by the server):

The body is `{"port": 8098}` (`protocol.ReachabilityRequest`). Yomi Connect connects to the source IPv4 address of this request (determined as for the address update; the body cannot name an address) on that port, over IPv4, and does a TLS handshake with SNI `<id>.<zone>`, without verifying the certificate, within 8 seconds in total (`protocol.ReachabilityTimeout`; 5 seconds for the connection), so a client should wait longer than that (`client.CheckReachability` waits 15 seconds). It sends nothing else, reads no response and stores nothing. Send the request over IPv4 (`client.CheckReachability` does this).

| Status | Meaning |
|---|---|
| 200 | `{"ip": "<source IPv4>", "result": ..., "fingerprint": ...}` (`protocol.ReachabilityResponse`). `result` is `ok` (TLS handshake done; `fingerprint` is the lowercase hex SHA-256 of the leaf certificate's DER, for the server to compare with its own), `refused` (connection refused: the port is closed), `timeout` (nothing answered: filtered, or the line has no public IPv4 address of its own) or `no_tls` (something accepted the connection but no TLS handshake followed) |
| 400 | `invalid_json`, `invalid_port` (not between 1 and 65535) or `no_public_ip` (the request did not come from a public IPv4 address) |
| 401 | `invalid_signature` |
| 403 | `forbidden`: signed for a different server's `{id}` |
| 429 | Too many checks (10 per hour per server, 1000 per hour in total) |

Older versions of Yomi Connect answer 404 `not_found`.

`POST /v1/pair` (request a pairing code):

The body is optional. A TV that binds the code to itself generates a random secret and sends only its hash, `{"secretHash": "<base64url without padding of SHA-256(secret)>"}` (`protocol.PairStartRequest`). Yomi Connect stores the hash with the code and hands it to the server that claims the code; the server then requires the secret itself when the TV exchanges the code, so a code read off the screen by someone else is useless to them. Yomi Connect never sees the secret. Without a body (or with `{}`) the code is not bound, as for older TVs. A non-empty body must be JSON whatever its `Content-Type` (`text/plain` avoids a CORS preflight; `application/json` is allowed by the preflight).

| Status | Meaning |
|---|---|
| 201 | Code, `pollToken` and expiry time |
| 400 | `invalid_json` (a body that is not JSON) or `invalid_secret_hash` (a `secretHash` that is not 43 base64url characters encoding 32 bytes) |
| 413 | Body larger than 64 KB |
| 429 | Too many requests: 30 per hour per IP (IPv6 per /64), 300 per hour per IPv6 /48, or already 20 pending codes for this IPv4 address or IPv6 /48 |
| 503 | Too many open pairing codes (at most 10,000 at a time); try again later |

`GET /v1/pair/{token}` (polled by the TV):

| Status | Meaning |
|---|---|
| 202 | Not claimed yet (`{}`) |
| 200 | Claimed; `{"serverURL": ..., "lanURL": ...}` (`protocol.PairPollResponse`) with the server's addresses at the time of the claim. `serverURL` is the custom URL, or `https://<id>.<zone>:<port>` (the public port while internet access is on, no port for 443). `lanURL` is `https://lan.<id>.<zone>:<port>`, which always points at the LAN IP; a TV tries it first. `lanURL` is left out for a custom URL (and by older versions of Yomi Connect). After the first successful poll this stays retrievable for about a minute, then 404 |
| 410 | Code expired (10 minutes) without a claim |
| 404 | Unknown token (or already fetched and past that minute) |
| 429 | Too many polls from this IP (120 per minute) |
| 405 | `HEAD` is refused (only `GET` and the CORS `OPTIONS`); it does not start the one-minute window |

`POST /v1/pair/claim` (claimed by the server):

| Status | Meaning |
|---|---|
| 200 | Paired; `{"secretHash": ...}` (`protocol.ClaimResponse`) with the hash the TV sent when it requested the code, or `{}` if the code is not bound. Older versions of Yomi Connect answered 204 without a body; `client.ClaimPairing` treats that as an unbound code |
| 404 | Unknown or malformed code |
| 409 | Code has already been used |
| 410 | Code expired |
| 412 | The server has no address yet; call `PUT /v1/servers/{id}/address` first |
| 429 | Too many attempts (see limits) |

### Limits

Per-IP limits count IPv4 addresses one by one and IPv6 per /64, unless they say /48.

- Signed requests (all routes with `Yomi-Sig`): 600 per minute per IP, checked before the body is read or the database is queried. Ids that do not have the server id format are refused (401) without a database lookup.
- Registration: 5 per hour per IP, 20 per hour per IPv6 /48 and 500 per hour in total (only valid requests count against the total). A public key can be registered only once (409 `public_key_taken`). Registrations that never set an address are removed after 7 days, together with their DNS records (checked hourly); the server then gets 401 and can register again. A server with a LAN address that makes no signed request for 90 days (a running yomi-server fetches its configuration at least daily) has its DNS records removed (both A records and the ACME TXT values, checked hourly), so registrations that are never used again do not stay in the zone; its row stays, and its next signed request of any kind writes both names again (pointing at the LAN IP; a public address needs a new check, which the server's next update brings), so it keeps its hostname. Rows of servers with a custom URL have no A records and are never parked; rows themselves are never removed this way.
- Requesting a pairing code: 30 per hour per IP and 300 per hour per IPv6 /48; at most 20 pending codes per IPv4 address or IPv6 /48 (429) and 10,000 pending codes in total (503).
- Claiming: 10 per minute per server and per IP. Failed claims (unknown or malformed code): 20 per hour per server and 20 per hour per IP (IPv6 per /48); after that 429 until the hour is up. On top of that there are two global pools of 3000 failed claims per hour: one shared by servers registered less than 24 hours ago, one shared by older servers. When a pool is used up, the servers of that class get 429 for every claim (also with a valid code) until the window ends; the other class is not affected.
- Configuration (`GET /v1/config`): 30 per hour per server and 60 per hour per IP.
- Changing the address (`PUT /v1/servers/{id}/address`): 40 per hour per server (429). DNS is only called for a record whose IP changes (a new port alone is still stored). Switching to a custom URL deletes both of the server's A records. Updates for one server are serialized, so DNS and the database cannot diverge.
- Reachability checks (`POST /v1/servers/{id}/reachability`): 10 per hour per server (every request counts) and 1000 per hour in total (only valid requests from a public IPv4 address count).
- Checks of a public address (with `publicPort`) or a custom URL: 10 per hour per server and 1000 per hour in total, shared with the daily re-checks and the hourly retries of custom URLs; beyond that the update answers `publicCheck: rate_limited` and the name stays on the LAN IP (a custom URL stays unverified until a later check).
- ACME (`PUT`/`DELETE /v1/servers/{id}/acme-challenge`): 20 per hour per server; setting a challenge is also limited to 60 per hour per IP (IPv6 per /48) and 500 per hour in total, to protect the Let's Encrypt rate limit that all servers share until the zone is on the Public Suffix List. At most 4 distinct TXT values at a time on `_acme-challenge.<id>.<zone>`; a fifth returns 409 (clear old values first). Setting the same value again does not create a second record.
- Remember pass (`GET /remember`): 60 per minute per IP; beyond that a 429 page with `Retry-After: 60`. The other pages have no limit (they never touch the database).
- Every rate limiter tracks at most 100,000 keys; when it is full, a new key evicts an arbitrary tracked one (which then starts a fresh window), so filling the table from many addresses (an IPv6 /48 holds 65,536 /64s) cannot lock out new callers. The global caps use a single key and are never evicted. Where a /64 limit and a /48 limit both apply (registration, `POST /v1/pair`), the /48 is checked before the /64 key is stored, and a /64 over its own limit does not count against its /48.

## Pages

Yomi Connect also serves three small HTML pages on `https://connect.yomi.watch` (package `internal/web`, Go `html/template`, Dutch or English by `Accept-Language`: the highest-weighted `nl*` or `en*` entry wins, otherwise English; `Content-Language` and `Vary: Accept-Language` are set). Two URLs are **stable and may never move**:

- `https://connect.yomi.watch/` is linked from **Sign in** on the yomi.watch website; it forwards to the entry page `/go`, so the entry page itself may move.
- `https://connect.yomi.watch/p/<code>` is encoded in the QR code the TV shows while pairing.

| Page | What it does |
|---|---|
| `/p/<code>` | "Pair a TV": shows the code (two groups of three), the servers this browser used before and an address field; the browser then goes to `<server>/pair?code=<code>`, where you sign in and pair. The code is normalized with `protocol.NormalizeCode`; an invalid code gives a 404 page "This code is not right. Scan the QR code on your TV again." |
| `/go` | "Go to your server": the servers this browser used before and an address field; the browser then goes to `<server>/login`. |
| `/remember?server=<origin>&back=<url>` | Sent by a Yomi server after you sign in. `server` must be an `https` origin (normalized: lower-case host, no path, query or fragment, `:443` dropped) of a registered, unblocked server (`api.KnownOrigin`): `https://<id>.<zone>[:<port>]` with the port of its address (the public port while internet access is on and verified), or with its LAN port, whether internet access is off or on (the same registered server either way); or its custom URL once Connect has verified it ([Custom URLs](#custom-urls)); never `lan.<id>.<zone>`. `back` must be an absolute `https` URL on that same origin with a path. If this browser's list already has the server, the page updates its entry (name, last used) and replaces itself with `back`. A server the list does not have yet is only added after the visitor confirms it: the page shows its name and host with "Remember" and "Don't remember", and both go on to `back`. Anyone can register a server and send a `/remember` link for it, so a silent add would let them put their server at the top of a victim's list ("last used") for the next TV pairing. Without scripts there is a `<noscript>` link "Continue" and nothing is remembered. Anything else gives a 400 page "Yomi Connect does not know this address." without a link to it, so the page cannot send anyone to an arbitrary address; its "Back" button (shown by `pages.js`) goes back in the browser history. Only `server` and `back` are read; other parameters are ignored and never echoed. |

The pages store nothing on the server and Yomi Connect does not log page requests: the list of servers lives only in the browser. Connect never learns usernames, passwords or email addresses; a server's name travels to `/remember` in the URL fragment (`#name=…`), which browsers never send.

Every page is sent with `Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'` (no inline scripts or styles, no third-party requests), `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff` and `Cache-Control: no-store`.

**In the browser.** `pages.js` (an ES module with `servers.js`) keeps the list of servers this browser used in `localStorage` under `yomi.servers`: at most ten entries `{url, name, lastUsed}`, newest first, only on the visitor's own device. Yomi Connect never sees the list, makes no requests from the scripts, and never learns usernames, passwords or email addresses. The name of a server travels only in the URL fragment (`#name=...`, never sent to any server). The pages' CSP (`default-src 'none'; script-src 'self'; style-src 'self'; ...`) forbids inline scripts and styles. Caddy does not log `/p/*` or `/remember*`.


## Configuration

Everything is configured via environment variables.

| Variable | Default | Meaning |
|---|---|---|
| `YOMI_CONNECT_ADDR` | `:8080` | Listen address |
| `YOMI_CONNECT_DB` | `yomi-connect.db` | Path to the SQLite database (`/data/yomi-connect.db` in Docker) |
| `YOMI_CONNECT_ZONE` | `yomi.direct` | DNS zone under which server addresses are created |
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
node --test internal/web/static/*.test.mjs   # remembered-servers helpers of the pages
YOMI_DNS=memory go run ./cmd/yomi-connect
curl -s -X POST localhost:8080/v1/pair
```

With `YOMI_DNS=memory`, DNS records are only kept in memory.

## Deployment

Yomi Connect runs natively on one Debian 12 or 13 VPS, without Docker:

| Part | Installed from | Listens on |
|---|---|---|
| Caddy (TLS for `connect.yomi.watch`, reverse proxy; optionally the static TV app at `tv-app.yomi.watch`) | Caddy's apt repository | 80, 443 (tcp + udp) |
| yomi-connect (static binary under systemd, hardened unit) | GitHub release, `/opt/yomi-connect/releases/<version>/` | 127.0.0.1:8080 |
| PowerDNS Authoritative **4.9 or newer** (SQLite backend, authoritative for `yomi.direct`) | `repo.powerdns.com` (`auth-49` series, pinned in `/etc/apt/preferences.d/yomi-powerdns`); Debian 12's own 4.7 is too old for the API's rrset filtering | 53 (tcp + udp); API on 127.0.0.1:8081 |

Everything lives in `deploy/`:

| File | Purpose |
|---|---|
| `setup-vps.sh` + `vps.env.example` | One-time (and re-runnable) server setup |
| `remote-setup.sh` | Runs either setup on its VPS from this checkout: checks the config, copies the files afresh, runs the setup over `ssh -t` |
| `setup-secondary.sh` + `secondary.env.example` | Optional second name server of your own (NSD), see [Secondary DNS](#3-secondary-dns-optional-recommended) |
| `activate.sh` | Installed as `/usr/local/sbin/yomi-connect-activate`: verifies the checksum and release signature, installs and activates a release; rolls back if `/healthz` fails |
| `backup.sh`, `watchdog.sh` | Daily database backup; restart a service that stops answering |
| `deploy.sh` | Manual deploy from a Mac (emergencies) |
| `tv-activate.sh` | Installed (with `TV_APP_HOST`) as `/usr/local/sbin/yomi-tv-activate`: verifies a signed TV app release, installs and activates it; switches back if Caddy does not serve it, see [TV app](#tv-app-optional) |
| `deploy-tv.sh` | Manual TV app deploy from a Mac (emergencies; normal TV releases come from the yomi-tv repository), `--list` and `--switch` (rollback) |
| `files/` | systemd units and timers, Caddyfile and PowerDNS templates, sshd/fail2ban/unattended-upgrades config |
| `test/` | Script tests (`deploy/test/run.sh`; uses Docker on macOS, runs in CI). Optional, with Docker: `smoke_container.sh` (setup in Debian 12/13 containers, PowerDNS DNS/API/TSIG checks, signed TV app releases through `deploy-tv`'s sudo rule and a real Caddy), `smoke_secondary.sh` (primary and secondary in one container: TSIG transfer, NOTIFY, no transfers from the secondary, a wrong key refused) and `e2e_systemd.sh` (full setup with systemd, deploys over SSH, rollback, watchdog, backup) |

The `Dockerfile` in the repository root is for local use only.

### 1. Set up the VPS

On your Mac, create the keys. Deploy keys can only activate releases; signing keys decide which binaries the VPS accepts, so a stolen deploy key alone cannot install code:

```sh
# Deploy keys (SSH login of the deploy user): one for GitHub Actions, one with a passphrase for manual deploys
ssh-keygen -t ed25519 -N '' -C yomi-connect-deploy -f ~/.ssh/yomi-connect-deploy
ssh-keygen -t ed25519 -C yomi-connect-manual-deploy -f ~/.ssh/yomi-connect-manual-deploy
# Release signing keys: your own (with a passphrase, kept only on your machine; or -t ed25519-sk) and one for CI
ssh-keygen -t ed25519 -C release-owner -f ~/.ssh/yomi-connect-release
ssh-keygen -t ed25519 -N '' -C release-ci -f ~/.ssh/yomi-connect-release-ci
# Optional, recommended: a key pair for encrypted backups (the private key never goes to the VPS)
age-keygen -o ~/yomi-backup.agekey
```

Fill in the configuration (`deploy/*.env` is ignored by git, except the example; keep it `chmod 600`, setup fixes a group/world-readable file):

```sh
cp deploy/vps.env.example deploy/vps.env
chmod 600 deploy/vps.env
$EDITOR deploy/vps.env
```

Set at least the admin user and key, `VPS_IPV4` (and `VPS_IPV6`), `DEPLOY_PUBKEYS` (both deploy `.pub` files, one per line; the older single `DEPLOY_SSH_KEY` still works and is added to them), `RELEASE_SIGNING_PUBKEYS` (both release `.pub` files, one per line; required), `BACKUP_AGE_RECIPIENTS` (the `age1...` public key) and the secondaries. `DNS_RATELIMIT_QPS` (default 50) sets the per-source query limit on port 53. `TV_APP_HOST` (e.g. `tv-app.yomi.watch`; empty: none) adds the [TV app](#tv-app-optional) site and then requires `TV_DEPLOY_PUBKEYS` and `TV_RELEASE_SIGNING_PUBKEYS`.

`deploy/remote-setup.sh` does the rest from this checkout: it checks `deploy/vps.env` here, copies `deploy/` (without the tests and other `*.env` files) into a fresh `~/yomi-connect-deploy` on the VPS, replacing the old copy only once the new one is complete, and runs the setup there over `ssh -t`, so it can ask questions. The host and user come from `VPS_IPV4` and `ADMIN_USER`. The first run on a fresh VPS goes as root:

```sh
deploy/remote-setup.sh --user root
```

After the first run root can no longer log in over SSH. Every later run (after changing `vps.env` or the scripts, or to finish a skipped step) goes as the admin, with sudo:

```sh
deploy/remote-setup.sh
```

`--host`, `--port` and `--identity` override the address and SSH settings, `--config` the file, and `--yes` is passed to the setup.

sshd allows 4 authentication attempts (`MaxAuthTries 4`). If your SSH agent holds many keys, log in with `-o IdentitiesOnly=yes -i ~/.ssh/<your key>` (or `IdentitiesOnly yes` in `~/.ssh/config`) so the right key is offered first.

`setup-vps.sh --check` only validates `vps.env`. The script refuses to run on anything but Debian 12/13 or as non-root, and it is safe to re-run after changing `vps.env` (it only rewrites files whose content changed). What it does:

- Creates the admin user with your key and sudo (`ADMIN_SUDO=nopasswd`, or `password` to be asked for one). With `nopasswd` the admin SSH key alone gives root; `password` is the safer choice.
- Unattended upgrades (Debian security and point releases, PowerDNS and Caddy repositories; automatic reboot at `AUTO_REBOOT_TIME` when an update needs one: by default 04:30 if a secondary is configured and never without one, because a reboot takes this name server offline for a few minutes), fail2ban for SSH (journal backend), ufw allowing only SSH, 53, 80 and 443 (SSH is allowed before the firewall is enabled, including the port of the current session). Setup warns when the PowerDNS or Caddy repository's `Origin` does not match the unattended-upgrades config (those packages would then never update automatically).
- A per-source rate limit on port 53 (a managed block in `/etc/ufw/before.rules` and `before6.rules`, hashlimit): `DNS_RATELIMIT_QPS` UDP queries per second per address (IPv6 per /64), burst twice that, and new TCP connections at a fifth of it (at least 2 per second). Loopback and the secondary, NOTIFY and unsigned-AXFR addresses are exempt. If ufw rejects the rules, the files are restored and setup stops.
- journald keeps logs for at most 30 days (`/etc/systemd/journald.conf.d/50-yomi-retention.conf`).
- SSH hardening (`/etc/ssh/sshd_config.d/10-yomi-hardening.conf`: keys only, no root login, `AllowUsers` the admin and the deploy user): only after checking that your key is installed and the admin can sudo, and after you confirm in a second terminal that `ssh <admin>@<ip> sudo -n true && echo OK` works (with `ADMIN_SUDO=password`: `ssh -t <admin>@<ip> 'sudo -v && echo OK'`). The new config is checked with `sshd -t` (and rolled back if it fails) before sshd is reloaded; the current session stays open. Answering anything but `yes` skips this step; re-run later.
- PowerDNS: SQLite database `/var/lib/powerdns/pdns.sqlite3`, config `/etc/powerdns/pdns.d/yomi.conf`, API key generated once, zone `yomi.direct` (kind primary, `SOA-EDIT-API=DEFAULT`, NS records for this VPS and the secondaries, `_psl` TXT if `PSL_TXT` is set). PowerDNS only gets scrypt hashes of the API key and of a generated `webserver-password`; the plain API key lives only in `/etc/yomi-connect/env`. Zone transfers (AXFR) always require the TSIG key, from any address (`allow-axfr-ips` stays empty); only addresses listed in `AXFR_ALLOW_UNSIGNED_IPS`, meant for a secondary provider without TSIG support, may transfer without it. NOTIFY goes to the NS names and `SECONDARY_NOTIFY_IPS` (default: the plain addresses in `SECONDARY_AXFR_IPS`). TCP is limited to 512 connections, 4 per client and 20 s per connection (PowerDNS cannot exempt the secondaries from this; 4 still leaves room for AXFR). Beyond the firewall limit above PowerDNS has no response rate limiting; put dnsdist in front if abuse ever becomes a problem.
- Caddy with `/etc/caddy/Caddyfile` (compression, security headers, JSON access log in the journal: `journalctl -u caddy`; requests to `/v1/pair/{token}` are not logged, whatever the method, since the token gives access to the pairing result; `/healthz` answers 404 from outside). Caddy's admin API listens on the unix socket `/run/caddy/admin.sock` (directory 0750, via the drop-in `/etc/systemd/system/caddy.service.d/10-yomi-admin-socket.conf`) instead of `localhost:2019`. With `TV_APP_HOST` set, a second site serves the TV app from `/var/www/yomi-tv/current` (see [TV app](#tv-app-optional)).
- The `yomi-connect` system user, `/etc/yomi-connect/env` (root only, read by systemd), the systemd unit (sandboxed; it may only bind its listen port and, with PowerDNS, only talk to localhost and public addresses, never to private, link-local, CGNAT or multicast networks: the reachability check and the check of a public address dial servers on the internet), and the backup and watchdog timers (their units are sandboxed too).
- `/etc/yomi-connect/release-signers` (root, 0644): the `RELEASE_SIGNING_PUBKEYS` in `allowed_signers` format, namespace `yomi-connect-release`; each key's comment names the signer in the logs.
- A `deploy` user whose keys (one `restrict,command=` line per key in `DEPLOY_PUBKEYS`) may only run `sudo /usr/local/sbin/yomi-connect-activate` (sudoers allows exactly that command without arguments). Deploy keys can only activate signed releases.
- With `TV_APP_HOST`: a `deploy-tv` user, the same way for the TV app (`TV_DEPLOY_PUBKEYS`, only `sudo /usr/local/sbin/yomi-tv-activate` without arguments), `/etc/yomi-connect/tv-release-signers` (`TV_RELEASE_SIGNING_PUBKEYS`, namespace `yomi-tv-release`) and `/etc/yomi-connect/tv-app.conf` (the host name `yomi-tv-activate` checks). See [TV app](#tv-app-optional).

Generated secrets (TSIG secret if `TSIG_SECRET` is empty, PowerDNS's web server password and the hashes PowerDNS gets) are kept in `/etc/yomi-connect/secrets` and reused (an older install's plain API key is moved from there to `/etc/yomi-connect/env`), and passed to tools via files or stdin rather than command-line arguments; a generated TSIG secret is printed once. At the end the script prints the DNS records, the secondary and GitHub settings below, and a verification checklist.

### 2. DNS at the registrar

In the `yomi.watch` zone at the registrar (mijn.host), with the VPS address:

| Name | Type | Value |
|---|---|---|
| `connect.yomi.watch` | A (and AAAA) | VPS |
| `ns1.yomi.watch` | A (and AAAA) | VPS |
| `tv-app.yomi.watch` | A (and AAAA) | VPS (only with `TV_APP_HOST`) |

For the domain `yomi.direct`, at its registrar: set its name servers to `ns1.yomi.watch` and each secondary's name server (e.g. `ns2.he.net`), and remove any records or parking the registrar put in it (it only holds what PowerDNS serves). No glue is needed: `ns1.yomi.watch` lies outside `yomi.direct`, so its plain A record in `yomi.watch` is enough. The server names live on a domain of their own, apart from `yomi.watch`, so a blocklist that acts on a whole domain after abuse of one server never hits the website, `connect.yomi.watch` or its mail.

### 3. Secondary DNS (optional, recommended)

Any service that does AXFR + NOTIFY with TSIG works (Hurricane Electric, BuddyNS, ClouDNS, a second server of your own). Add `yomi.direct` there as a secondary zone with this VPS as primary and the TSIG key (`TSIG_KEY_NAME`, `TSIG_ALGORITHM`, secret), and put its name servers in `SECONDARY_NS`, its transfer addresses in `SECONDARY_AXFR_IPS` and (if different) its NOTIFY addresses in `SECONDARY_NOTIFY_IPS`. Re-run `setup-vps.sh`.

#### A second name server of your own

`setup-secondary.sh` sets up a fresh Debian 12/13 VPS (best at another provider or in another data centre) as the secondary: NSD from Debian transfers the zone from the primary with the TSIG key, follows its NOTIFYs and answers on the VPS's public addresses. It serves no transfers itself. The admin user, unattended-upgrades (automatic reboots at 05:30, an hour after the primary), fail2ban, ufw (SSH and 53 only, with the DNS rate limit; the primary is exempt), sshd hardening and journal retention are `setup-vps.sh`'s own steps. There is no limit on the zone's size, unlike free secondary services.

1. Name it, e.g. `ns2.yomi.watch`, and give it an A (and AAAA) record in `yomi.watch` at the registrar.
2. On the primary, in `vps.env`: `SECONDARY_NS=ns2.yomi.watch` and `SECONDARY_AXFR_IPS="<its IPv4> <its IPv6>"` (`SECONDARY_NOTIFY_IPS` empty: the same addresses). Re-run `setup-vps.sh`; the summary prints the TSIG secret (later: `sudo grep TSIG_SECRET /etc/yomi-connect/secrets`).
3. Copy `deploy/secondary.env.example` to `deploy/secondary.env` (`chmod 600`), fill it in (`PRIMARY_IPS` is the primary's `VPS_IPV4` and `VPS_IPV6`, `TSIG_SECRET` the secret from step 2) and check it: `deploy/setup-secondary.sh --check --config deploy/secondary.env`.
4. Run it from this checkout, the first time as root: `deploy/remote-setup.sh --secondary --user root`. It copies only what the script needs (never the primary's `vps.env`) into a fresh `~/yomi-secondary` and runs `setup-secondary.sh` there. It waits up to 30 s for the zone and warns if it does not come (the primary does not list this address in `SECONDARY_AXFR_IPS`, or the secrets differ; `journalctl -u nsd`). Later runs go as the admin: `deploy/remote-setup.sh --secondary`.
5. At the registrar of `yomi.direct`: add `ns2.yomi.watch` to its name servers.
6. Verify: `dig +norecurse @<secondary> yomi.direct SOA` shows the same serial as the primary.

### 4. GitHub

In the repository settings:

- Environment `production` with the secrets below:
  - `VPS_SSH_KEY`: the private CI deploy key (`cat ~/.ssh/yomi-connect-deploy`),
  - `VPS_KNOWN_HOSTS`: the host key lines printed by `setup-vps.sh` (pins the VPS's SSH host key).
- Environment `release-signing` with the secret `RELEASE_SIGNING_KEY`: the private CI signing key (`cat ~/.ssh/yomi-connect-release-ci`). It is separate from `production`, so the deploy key and the signing key are never in the same job.
- Protect both environments: Deployment branches and tags, "Selected branches and tags", only tags matching `v*`, plus required reviewers (and "Prevent self-review" once there are other collaborators). Without a tag rule a workflow on any branch can declare the environment and read its secrets.
- A tag ruleset (Settings, Rules, Rulesets) for `v*` so that only maintainers can create, move or delete release tags: GitHub runs the workflow file from the tagged commit, so whoever can tag can change what gets built and deployed.
- Let Dependabot open pull requests (`.github/dependabot.yml` updates actions, Docker base images and Go modules weekly).
- Variables: `VPS_HOST` (the VPS IPv4 address; it must be the IP, not a host name, because `VPS_KNOWN_HOSTS` pins the host key for that address), `VPS_ARCH` (`amd64` or `arm64`, default `amd64`), `VPS_SSH_PORT` (only if not 22).

### 5. Releases and deploys

Publishing a GitHub release (tag `v1.2.3`; the format `v?MAJOR.MINOR.PATCH[-suffix]` is enforced) runs `.github/workflows/release.yml`: tests, a static `linux/<VPS_ARCH>` build with the version embedded (`-ldflags "-X main.version=<tag>"`), the binary, its `.sha256` and a build provenance attestation (check with `gh attestation verify <file> --repo yomiwatch/yomi-connect`), then a `sign` job in the `release-signing` environment that signs the binary (`ssh-keygen -Y sign`, namespace `yomi-connect-release`) and attaches `<asset>.sig`, and then the deploy job in the `production` environment. Release assets are never overwritten; prereleases are built and signed but not deployed, and promoting a prerelease to a release reuses its binary and signature and deploys them. The deploy job streams `"<version> <sha256> <signature>"` (the signature is the base64 of the armored `.sig`) plus the binary over SSH to the deploy user. `yomi-connect-activate` then:

1. checks the header and the checksum, then the signature against `/etc/yomi-connect/release-signers` (it refuses to deploy when that file is missing, empty or writable by others), and only then makes the binary executable and checks, in a sandboxed transient systemd unit, that `yomi-connect -version` reports the same version;
2. installs it as `/opt/yomi-connect/releases/<version>/yomi-connect` and switches the `current` symlink;
3. restarts the service and waits up to 30 s for `GET /healthz` to return 200 with the new version;
4. on failure switches back to the previous release, restarts it and exits non-zero (the workflow fails, with the service log in its output);
5. keeps the last 5 releases.

Manual deploy from a checkout (runs vet and tests, builds, signs with your own release key and uses the same activate command). Save the `VPS_KNOWN_HOSTS` lines printed by setup in `~/.ssh/yomi-connect-known_hosts` first; the host key is never accepted on first use:

```sh
deploy/deploy.sh --host 203.0.113.10 [--version v1.2.3] [--arch arm64] \
    [--signing-key ~/.ssh/yomi-connect-release] [--identity ~/.ssh/yomi-connect-manual-deploy] \
    [--known-hosts ~/.ssh/yomi-connect-known_hosts] [--force-dirty] [--skip-tests]
```

The defaults can also be set with `YOMI_SIGNING_KEY`, `YOMI_DEPLOY_IDENTITY` and `YOMI_KNOWN_HOSTS`; with a `.pub` file as `--signing-key` the key is taken from ssh-agent. The working tree must be clean unless `--force-dirty` (the version then ends in `.dirty`); `--skip-tests` prints a warning.

Known limitation: the signature covers the binary, not the version string, so whoever holds a deploy key can still reinstall an older signed release (a downgrade, never unsigned code).

On the VPS, `sudo yomi-connect-activate --list` lists the installed releases and `sudo yomi-connect-activate --switch v1.2.2` rolls back to one of them.

### 6. Verify

```sh
dig +norecurse @203.0.113.10 yomi.direct SOA    # "aa" flag, serial
dig +norecurse @ns2.he.net yomi.direct SOA      # each secondary: same serial
dig +trace yomi.direct NS                       # delegation from .direct
ssh admin@203.0.113.10 curl -fsS 127.0.0.1:8080/healthz   # {"status":"ok","version":"v1.2.3"} (public /healthz is 404)
ssh admin@203.0.113.10 'sudo systemctl status yomi-connect pdns caddy; sudo ufw status; sudo fail2ban-client status sshd; systemctl list-timers "yomi-connect-*"'
```

Then pair a TV from yomi-server with the "Automatic" address option.

### TV app (optional)

The Yomi TV app (repository `yomi-tv`, a static Vite build) can be served from the same VPS at `TV_APP_HOST`. Its releases work like Connect's: GitHub Actions in the yomi-tv repository builds, signs and streams a release to a restricted deploy user, and the VPS only installs releases signed by a listed key. No sudo password is needed.

| | Connect | TV app |
|---|---|---|
| Deploy user (sshd `AllowUsers`) | `deploy` | `deploy-tv` |
| Its keys (vps.env) | `DEPLOY_PUBKEYS` | `TV_DEPLOY_PUBKEYS` |
| Forced command (sudoers: exactly this, no arguments) | `yomi-connect-activate` | `yomi-tv-activate` |
| Signing keys (vps.env) | `RELEASE_SIGNING_PUBKEYS` | `TV_RELEASE_SIGNING_PUBKEYS` |
| Signers file, namespace | `/etc/yomi-connect/release-signers`, `yomi-connect-release` | `/etc/yomi-connect/tv-release-signers`, `yomi-tv-release` |
| Releases | `/opt/yomi-connect/releases/<version>/` | `/var/www/yomi-tv/releases/<version>/` |

Separate users and namespaces: a yomi-tv deploy key cannot activate Connect (and the other way round), and a signature made for one never validates the other, even when the same signing key is listed for both.

**Keys** (on your Mac):

```sh
# Login keys of deploy-tv: one for the yomi-tv repository's GitHub Actions, one with a passphrase for manual deploys
ssh-keygen -t ed25519 -N '' -C yomi-tv-deploy -f ~/.ssh/yomi-tv-deploy
ssh-keygen -t ed25519 -C yomi-tv-manual-deploy -f ~/.ssh/yomi-tv-manual-deploy
# CI signing key for yomi-tv (your own ~/.ssh/yomi-connect-release signs manual TV deploys too)
ssh-keygen -t ed25519 -N '' -C yomi-tv-release-ci -f ~/.ssh/yomi-tv-release-ci
```

**vps.env**, then re-run `setup-vps.sh` (step 1):

```sh
TV_APP_HOST=tv-app.yomi.watch
TV_DEPLOY_PUBKEYS="<contents of ~/.ssh/yomi-tv-deploy.pub>
<contents of ~/.ssh/yomi-tv-manual-deploy.pub>"
TV_RELEASE_SIGNING_PUBKEYS="<contents of ~/.ssh/yomi-connect-release.pub>
<contents of ~/.ssh/yomi-tv-release-ci.pub>"
```

Add the A (and AAAA) record of `TV_APP_HOST` at the registrar (step 2). Setup adds a second site to the Caddyfile, creates `/var/www/yomi-tv/releases/` (root, 0755) and the `deploy-tv` user. Until the first release there is no `current` and every request gets 404; Caddy gets the certificate as soon as the DNS record points at the VPS (the post-deploy check needs it).

**GitHub, repository yomi-tv** (as in step 4, with the TV keys): environment `production` with `VPS_SSH_KEY` (`cat ~/.ssh/yomi-tv-deploy`) and `VPS_KNOWN_HOSTS` (the same host key lines), environment `release-signing` with `RELEASE_SIGNING_KEY` (`cat ~/.ssh/yomi-tv-release-ci`), variables `VPS_HOST` (the VPS IPv4 address) and `VPS_SSH_PORT` (only if not 22). Restrict both environments to tags `v*` with required reviewers, and add a tag ruleset for `v*`.

**Releases.** Publishing a yomi-tv release (tag `v0.1.0`; the format `v?MAJOR.MINOR.PATCH[-suffix]` is enforced, here and on the VPS) runs yomi-tv's `.github/workflows/release.yml`: `npm ci`, `npm test`, typecheck, `npm run build`, a deterministic `yomi-tv-<tag>.tar.gz` of `dist/` with its `.sha256` and a build provenance attestation, a `sign` job in `release-signing` that attaches `<asset>.sig` (namespace `yomi-tv-release`), and a `deploy` job in `production` that streams `"<version> <sha256> <signature>"` plus the tarball to `deploy-tv`. Prereleases are built and signed but not deployed; promoting one deploys its assets. `yomi-tv-activate` then:

1. checks the header and the checksum, then the signature against `/etc/yomi-connect/tv-release-signers` (it refuses when that file is missing, empty or writable by others), and refuses a version that is already installed;
2. only then looks into the tarball: regular files and directories only (no symlinks, hard links or devices), no absolute paths, `..` or control characters in names, at most 200 MB packed and unpacked and 10000 entries, `index.html` at the top;
3. unpacks it into a temporary directory and installs it as `/var/www/yomi-tv/releases/<version>/` (root:root, files 0644, directories 0755; the files get the install time, so Caddy's ETags change with every release), and switches `current` atomically;
4. fetches `https://<TV_APP_HOST>/` from Caddy on 127.0.0.1 (`curl --resolve`, `-k`: the check is about the content) and compares it with the release's `index.html`; if it does not match within 10 s it switches back to the previous release (or removes `current` on a first release), removes the new one and exits non-zero;
5. keeps the 5 newest releases plus the one that was live before. Two deploys never overlap (`/run/yomi-tv-activate.lock`).

**Manual deploy** from a yomi-connect checkout next to the yomi-tv one, with your own keys (no sudo; the same command and checks as CI):

```sh
deploy/deploy-tv.sh --host 203.0.113.10 [--build] [--skip-tests] [--version v0.1.1] [--tv-dir ../yomi-tv] \
    [--signing-key ~/.ssh/yomi-connect-release] [--identity ~/.ssh/yomi-tv-manual-deploy] \
    [--known-hosts ~/.ssh/yomi-connect-known_hosts] [--port 22] [--force-dirty]
```

`--build` runs `npm test` (unless `--skip-tests`) and `npm run build` in the yomi-tv checkout first; without it the existing `dist/` is deployed. The yomi-tv working tree must be clean unless `--force-dirty`. The version defaults to `git describe` of the checkout plus `manual.<UTC time>` (`v0.1.0-manual.20261126T190400Z`, `v0.1.0-3.g5217a6f.manual.…`; without a tag `v<package.json version>-g<commit>.manual.…`), so it never collides with a release tag. With a `.pub` file as `--signing-key` the key is taken from ssh-agent. Defaults from the environment: `YOMI_TV_DIR`, `YOMI_TV_DEPLOY_IDENTITY`, `YOMI_TV_SIGNING_KEY` (else `YOMI_SIGNING_KEY`), `YOMI_KNOWN_HOSTS`.

**Rollback** (as the admin; sudo may ask for the password):

```sh
deploy/deploy-tv.sh --host 203.0.113.10 --list                 # * marks the live release
deploy/deploy-tv.sh --host 203.0.113.10 --switch v0.1.0        # [--user admin] [--admin-identity KEY]
# or on the VPS: sudo yomi-tv-activate --list / sudo yomi-tv-activate --switch v0.1.0
```

`--switch` runs the same Caddy check and switches back if it fails. It also accepts releases installed by the earlier admin-and-sudo `deploy-tv.sh` (names like `20261126T190400Z-5217a6f`). Nothing needs restarting: Caddy follows the symlink on every request.

Known limitation (as for Connect): the signature covers the tarball, not the version string, so whoever holds a TV deploy key can install an older signed tarball under a new version name (a downgrade, never unsigned content).

Caching: `/` and `/index.html` are sent with `Cache-Control: no-cache` (always revalidated, so a deploy is picked up at the next load), files under `/assets/` (Vite's hashed names) with `public, max-age=31536000, immutable`. There is no fallback to `index.html`: the app only lives at `/`, any other path is a 404. The site has compression, the JSON access log, HSTS, `nosniff` and `Referrer-Policy: no-referrer`, but deliberately no Content-Security-Policy (the app talks to any home server) and no `X-Frame-Options` (the TV platform may embed it).

#### Upgrading a VPS that deploys the TV app as the admin

For a VPS set up with the first TV app version (`deploy-tv.sh` as the admin with sudo), with a TV release already live. The existing releases and `current` stay as they are; `yomi-tv-activate --list` and `--switch` handle them.

1. Create the three TV keys above (`yomi-tv-deploy`, `yomi-tv-manual-deploy` with a passphrase, `yomi-tv-release-ci`). Your own signing key stays `~/.ssh/yomi-connect-release`.
2. Add `TV_DEPLOY_PUBKEYS` and `TV_RELEASE_SIGNING_PUBKEYS` to `deploy/vps.env` (`TV_APP_HOST` is already set) and check it: `deploy/setup-vps.sh --check --config deploy/vps.env`.
3. Copy `deploy/` and re-run setup as the admin (step 1): `deploy/remote-setup.sh`. `AllowUsers` gains `deploy-tv`, so setup asks again to confirm the admin login in a second terminal before reloading sshd; answer `yes` (otherwise `deploy-tv` cannot log in yet; re-run).
4. Check on the VPS: `sudo yomi-tv-activate --list` shows the live release with `*`; `sudo -l -U deploy-tv` shows only `/usr/local/sbin/yomi-tv-activate ""`. Optional cleanup: `sudo rm -f /var/www/yomi-tv/.lock` (the old script's lock file; harmless) and any `/tmp/yomi-tv-deploy.*` left by an aborted old deploy.
5. First deploy through the new path, from the Mac: `deploy/deploy-tv.sh --host 203.0.113.10 --build` (prompts for the passphrases of the manual deploy key and the signing key, no sudo password). Then `deploy/deploy-tv.sh --host 203.0.113.10 --list`.
6. GitHub, repository yomi-tv: the environments, secrets, variables and tag ruleset above. Then publish a release (e.g. `v0.1.0`) to deploy from CI.
7. Rollback to the old release if needed: `deploy/deploy-tv.sh --host 203.0.113.10 --switch <old name from --list>`.

### Operations

- Logs: `journalctl -u yomi-connect`, `-u pdns`, `-u caddy`, `-u yomi-connect-watchdog`, `-t yomi-connect-activate`, `-t yomi-tv-activate`.
- Watchdog (every minute): `curl 127.0.0.1:8080/healthz` and `dig @127.0.0.1 yomi.direct SOA`; after 3 consecutive failures it restarts that service. Services stopped on purpose (`systemctl stop`) are left alone, and yomi-connect is not checked during a deploy.
- Backups (daily around 03:30): `sqlite3 .backup` of `/var/lib/yomi-connect/yomi-connect.db` and `/var/lib/powerdns/pdns.sqlite3`, checked with `PRAGMA integrity_check`, gzipped into `/var/backups/yomi-connect/<YYYY-MM-DD>/`, 14 days kept (`BACKUP_DIR`, `BACKUP_KEEP_DAYS`). With `BACKUP_AGE_RECIPIENTS` set they are encrypted with age (`<name>.sqlite3.gz.age`, recipients in `/etc/yomi-connect/backup-recipients`) and no plaintext copy is kept; without it setup warns loudly. The PowerDNS backup contains the TSIG secret (and both contain all server records).
- Off-site copies: the backups are on the same disk, so pull them from a machine you control. Simplest: `rsync -a --rsync-path='sudo rsync' admin@203.0.113.10:/var/backups/yomi-connect/ ./yomi-backups/` (the backups are root-only). Better: a dedicated `backup-pull` user with read access to the `.age` files and `restrict,command="rrsync -ro /var/backups/yomi-connect"` in its `authorized_keys`, pulled by cron or launchd with `rsync -a backup-pull@203.0.113.10: ./yomi-backups/`; the VPS then holds no credentials for the off-site store and the age private key never touches it. Keep more than 14 days off-site, so that a compromise noticed late still leaves clean backups.
- Restore: stop the service (`yomi-connect` or `pdns`), remove stale `-wal` and `-shm` files next to the database, write the backup over the database (`age -d -i ~/yomi-backup.agekey <file>.age | gunzip -c > <db>` on your machine and copy it over, or `gunzip -c` for an unencrypted one), `chown` it to `yomi-connect` or `pdns`, start the service.
- Deploys and the watchdog share the lock `/run/yomi-connect-activate.lock`.
- Revoking a key: remove it from `RELEASE_SIGNING_PUBKEYS`, `DEPLOY_PUBKEYS`, `TV_RELEASE_SIGNING_PUBKEYS` or `TV_DEPLOY_PUBKEYS` and re-run setup. Emptying `TV_APP_HOST` removes the `deploy-tv` user's keys and sudo rule.
- Changing settings: edit `vps.env` and re-run `setup-vps.sh` as the admin (see step 1) (TMDB key, secondaries, PSL record, backups).
- Abuse (reports to abuse@yomi.watch; see [Public addresses and abuse](#public-addresses-and-abuse)): block a server by its id, the first label of `<id>.yomi.direct`, with the service's configuration:

  ```sh
  sudo systemd-run --pipe --wait --quiet -p User=yomi-connect -p UMask=0077 -p EnvironmentFile=/etc/yomi-connect/env \
      /opt/yomi-connect/current/yomi-connect block <id> phishing, report of 2026-11-26
  sudo systemd-run --pipe --wait --quiet -p User=yomi-connect -p UMask=0077 -p EnvironmentFile=/etc/yomi-connect/env \
      /opt/yomi-connect/current/yomi-connect unblock <id>
  ```

  `block` stores the block with the reason (all further words), then deletes both A records and the ACME TXT values; from then on every signed request of that server, pairing claims included, gets 403 `server_blocked`, and the janitor never removes it (so its key cannot register again). It takes effect in the running service at once (the block is in the database). If DNS fails, it says so: run it again. `unblock` points both names at the stored LAN IP again and lifts the block; a public address needs a new check, which the server's next update brings. Both are logged (`server blocked` / `server unblocked`, JSON on stdout, in the journal of the transient unit).

### Upgrading to the hardened release

An existing VPS and yomi-server need these one-time steps, in this order:

1. Create the new keys (step 1): the manual deploy key, the two release signing keys and (recommended) the age backup key.
2. Update `vps.env`: `DEPLOY_PUBKEYS`, `RELEASE_SIGNING_PUBKEYS` (required), `BACKUP_AGE_RECIPIENTS`, optionally `DNS_RATELIMIT_QPS`; `chmod 600` it.
3. GitHub (step 4): create the `release-signing` environment with `RELEASE_SIGNING_KEY`, restrict it and `production` to `v*` tags with required reviewers, and add the tag ruleset for `v*`.
4. Merge the new `release.yml` and re-run `setup-vps.sh` on the VPS together: after the re-run `yomi-connect-activate` refuses unsigned releases, so the old workflow can no longer deploy, and before it the old activate script does not understand the signature. The re-run asks again to confirm the admin login because the sshd config changed (`AllowUsers`); afterwards only the admin and deploy users can log in. Save the known_hosts lines for `deploy.sh`.
5. Release yomi-server with the updated `client` package at the same time as this service: the signature format (`nonce`, id in the signed message) is a hard cut-over, so old servers get 401 from the new service and new servers get 401 from the old one.
6. Before launch: submit `yomi.direct` to the Public Suffix List (set `PSL_TXT` and re-run setup for the `_psl` record).

## Setting up the DNS provider

### PowerDNS (recommended)

Yomi Connect is the authoritative source for `yomi.direct` through PowerDNS Authoritative and its HTTP API (on the VPS this is set up by the deployment scripts). Requirements:

- The API is enabled and only reachable locally: `api=yes`, `api-key=<secret>`, `webserver-address=127.0.0.1`, `webserver-port=8081`.
- The zone exists before Yomi Connect starts: `yomi.direct.`, kind `Master`, with SOA and NS records, and the zone metadata `SOA-EDIT-API` set to `DEFAULT` so every API change bumps the SOA serial and secondaries get a NOTIFY.
- PowerDNS Authoritative 4.8 or newer (Yomi Connect uses the API's rrset filtering); the VPS setup installs 4.9 from the official PowerDNS repository.
- Set `YOMI_DNS=powerdns` and `POWERDNS_API_KEY`; `POWERDNS_URL` and `POWERDNS_SERVER_ID` default to `http://127.0.0.1:8081` and `localhost`.

Yomi Connect only changes rrsets of the zone set in `YOMI_CONNECT_ZONE`: two A records per server, `<id>.<zone>` and `lan.<id>.<zone>` (`REPLACE`, TTL 60; deleted when the server switches to a custom URL; `<id>.<zone>` is deleted when the server is removed as stale; both are deleted when a server is inactive for 90 days and written again when it returns) and TXT records on `_acme-challenge.<id>.<zone>` (values added and removed one by one, TTL 60; the rrset is deleted when the last value goes, or as a whole when a stale server is removed). After every TXT change Yomi Connect asks PowerDNS to send a NOTIFY to the secondaries immediately, so they pick up ACME challenges within seconds; a failed NOTIFY is logged as a warning and does not fail the request (secondaries then catch up at the SOA refresh). DNS provider errors are logged with the operation, the server id and PowerDNS's status and message (never the API key). The API client does not follow redirects, so the API key is never sent elsewhere.

The unit tests use an in-memory fake of the API. To also test against a real PowerDNS:

```sh
docker run -d --rm -p 8081:8081 -e PDNS_AUTH_API_KEY=test powerdns/pdns-auth-49
YOMI_TEST_PDNS_URL=http://127.0.0.1:8081 YOMI_TEST_PDNS_KEY=test go test ./internal/dns -run Integration -v
```

The test creates and removes its own throwaway zone; without the variables it is skipped.

### Cloudflare (alternative)

Note that Cloudflare limits the number of records per zone (200 on the free plan), which a public deployment outgrows. Create an API token with the permission Zone, DNS, Edit for the zone of `yomi.direct` and set `CLOUDFLARE_API_TOKEN`; the zone ID is on the zone's overview page (`CLOUDFLARE_ZONE_ID`). Set `YOMI_DNS=cloudflare`.

### Other providers

Implement `dns.Provider` (`SetA`, `DeleteA`, `SetTXT`, `DeleteTXT`, `ClearTXT`) in a new file in `internal/dns` and add its name to `loadConfig` and `newProvider` in `cmd/yomi-connect`.

## Public addresses and abuse

Every server that turns on internet access gets a public name under `yomi.direct` with a valid certificate. To keep that from becoming free hosting for phishing (which could get `yomi.direct` onto blocklists; it is a domain of its own, so `yomi.watch` is kept out of that):

- Only servers that really run Yomi are published: the public A record is written after the check described under the address update, and checked again daily.
- Abuse contact: **abuse@yomi.watch** (the operator must create this mailbox and watch it). Yomi Connect's few pages ([Pages](#pages)) are only for pairing and signing in; this README and the `server_blocked` error message name the address.
- Kill switch: `yomi-connect block <id> [reason]` ([Operations](#operations)).
- The Public Suffix List entry below keeps action against one server from spreading to the others; it is a priority before launch.

## Custom URLs

A server may give a custom `https://` URL instead of a LAN address (behind its owner's own reverse proxy). Anyone can name any URL, so it only counts as the server's web address for the [Pages](#pages) (the remember pass, and with it the "Eerder gebruikt" list) once Connect has verified it, with the same check as a public address: Connect resolves the host to IPv4 addresses, dials the first public one (never a private, loopback, link-local, CGNAT or other non-public address) on the URL's port, requires a certificate valid for the host, and has `GET /api/v1/connect-proof?nonce=<fresh nonce>` (`Host:` the URL's host, with its port unless 443) sign the nonce with the key the server registered. So the proxy must pass `/api/` through to Yomi, as the TV needs anyway.

- The check runs when the server sets the URL. The same URL set again keeps its result (a failed one is retried after 10 minutes); a different URL, a LAN address or a block clears it.
- The hourly run (with the public-address re-checks) retries unverified custom URLs once an hour, so a proxy that came up later, or a server that set its URL before it listened, is verified within the hour; verified URLs are checked again daily, and a failed check makes them unverified.
- Hosts with only IPv6 addresses cannot be verified (the checks dial IPv4, like the other checks).
- Pairing does not depend on the check: a TV only ever gets the URL of the server that claimed its code.

## Public Suffix List

Because all servers live under `yomi.direct`, request that `yomi.direct` be added to the [Public Suffix List](https://publicsuffix.org/submit/) (pull request on `public_suffix_list.dat` in the private section, with a `_psl.yomi.direct` TXT record as proof, which must stay in place). Then servers do not share cookies and certificate rate limits count per server. Until it is listed, all servers share Let's Encrypt's limit of about 50 new certificates per week for `yomi.direct`, so get the entry in before launch. Base the request on isolation (every name under `yomi.direct` belongs to a different, untrusted owner), not on the rate limit: the PSL maintainers turn down requests made only for Let's Encrypt's limits. Never rely on the entry for security: old TV browsers ship old copies of the list.

## Client package

`github.com/yomiwatch/yomi-connect/client` is the Go package that `yomi-server` uses: `client.New(baseURL, privateKey, id)` with `Register`, `PutAddress` (returns a `protocol.AddressResponse`; with `PublicPort` set it connects over IPv4 only, so Connect sees the public IPv4 address), `SetAddress` and `SetCustomURL` (wrappers around `PutAddress` that drop the response), `SetChallenge`, `ClearChallenge`, `CheckReachability` (over IPv4 only, like `PutAddress` with `PublicPort`; returns a `protocol.ReachabilityResponse`), `ClaimPairing` and `Config`. `ClaimPairing` returns a `protocol.ClaimResponse` whose `SecretHash` is empty for unbound codes. Error responses are returned as `*client.Error{Status, Code, Message}`; compare `Code` with the `protocol.Code*` constants. The base URL must be `https://` (plain `http://` only for `localhost`, `127.0.0.1` and `[::1]`, for tests); otherwise every call returns the error that `Client.Err()` reports. The client does not follow redirects. The shared types and signing live in `protocol`.
