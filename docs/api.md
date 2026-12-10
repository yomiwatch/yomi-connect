# Yomi Connect API

The contract between Yomi Connect and its callers: yomi-server (through the Go `client` package), the TV app and browsers. How the service is run is in [operations.md](operations.md).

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
| `invalid_address_request` | 400 | `CodeInvalidAddressRequest` | Give either `lanIP` + `port`, `port` + `publicPort` (equal, without a LAN), or `customURL`, not a mix or none; `publicPort` with `lanIP` only together with `port` |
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
| `server_blocked` | 403 | `CodeServerBlocked` | The operator blocked this server for abuse (`yomi-connect block`); every signed request, pairing claims included, is refused and its names are gone. Only a request with a valid signature gets this code. Contact abuse@yomi.watch ([operations](operations.md#abuse)) |
| `server_too_old` | 426 | `CodeServerTooOld` | The server's API level (`X-Yomi-Api-Level`) is below the minimum this Connect supports; the Yomi server has to be updated. Only a request with a valid signature gets this code. `client.IsServerTooOld(err)` recognises it |

### API level

Every request of a Yomi server can carry `X-Yomi-Api-Level: <n>` (`protocol.HeaderAPILevel`; `client.Client.APILevel` sets it, 0 sends nothing). It is not part of the signed data, so the signature format is unchanged. A missing or unparsable header counts as level 1 (servers from before the header). A signed request below the minimum (currently 1) gets 426 `server_too_old` once its signature is valid. Compatibility rule (also in [design](design.md)): the minimum may only be raised to level L when the newest server release below L is at least 12 months old. Announce the raise first in versions.json (`connect.planned` with `from`) at least 3 months ahead; ship the raised constant only on or after `from`. A change that breaks servers below some level is only allowed together with raising the minimum above that level.

### Status codes per endpoint

`PUT /v1/servers/{id}/address` (set by the server):

The body is `{"lanIP": "192.168.2.6", "port": 8098}` (`protocol.AddressRequest`), optionally with `"publicPort": 8098` to turn internet access on, or `{"customURL": "https://media.example.com"}`. With a LAN address, `lan.<id>.<zone>` points at `lanIP`; `<id>.<zone>` points at the source IPv4 address of this request when `publicPort` is set and that address is verified (see below), otherwise at `lanIP`. The source address is the TCP peer, or the last `X-Forwarded-For` value only when the peer is a trusted proxy. Send the update over IPv4 (`client.PutAddress` does this when `publicPort` is set). Leaving `publicPort` out points `<id>.<zone>` back at the LAN IP. A custom URL deletes both A records. DNS is only called for a record whose IP changes, and for `lan.<id>.<zone>` when it was never written (servers registered before the LAN name get it on their first update). Updates without `publicPort` from older servers work as before.

**A server without a LAN** (on a VPS) sends only `{"port": 443, "publicPort": 443}`: both ports equal (else `invalid_address_request`), from a public IPv4 address (else `no_public_ip`). It has no `lan.<id>.<zone>` (a former one is deleted, and `lanHostname` is left out of the response), and `<id>.<zone>` exists only while the public address is verified: a failed check, a failed daily re-check, parking or a block deletes the name instead of pointing it at a LAN IP, and the next update that passes the check writes it again.

| Status | Meaning |
|---|---|
| 200 | LAN address set; `{"hostname": "<id>.<zone>", "lanHostname": "lan.<id>.<zone>", "publicIP": "<ip>", "publicCheck": "ok"}` (`protocol.AddressResponse`; `publicIP` only while internet access is on and verified, `publicCheck` whenever `publicPort` is set). Older versions of Yomi Connect answered 204 without a body; `client.PutAddress` then returns the zero response |
| 204 | Custom URL set. Connect also checks it with the proof route (see [Custom URLs](#custom-urls)); the answer does not depend on the result |
| 400 | `invalid_json`, `invalid_address_request`, `invalid_custom_url`, `invalid_lan_ip`, `invalid_port` or `no_public_ip` |
| 401 | `invalid_signature` |
| 403 | `forbidden`: signed for a different server's `{id}`, or `server_blocked` |
| 426 | `server_too_old` (every signed endpoint) |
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
| 429 | Too many checks (10 per hour per server, 20 per hour per source address, 1000 per hour in total) |

Older versions of Yomi Connect answer 404 `not_found`.

`POST /v1/pair` (request a pairing code):

The body is optional. A TV that binds the code to itself generates a random secret and sends only its hash, `{"secretHash": "<base64url without padding of SHA-256(secret)>"}` (`protocol.PairStartRequest`). Yomi Connect stores the hash with the code and hands it to the server that claims the code; the server then requires the secret itself when the TV exchanges the code, so a code read off the screen by someone else is useless to them. Yomi Connect never sees the secret. Without a body (or with `{}`) the code is not bound, as for older TVs; yomi-server from the release after 0.7.0 refuses to claim such a code (`tv_app_too_old`: the TV app has to be updated), since anyone who learns it could redeem it. A non-empty body must be JSON whatever its `Content-Type` (`text/plain` avoids a CORS preflight; `application/json` is allowed by the preflight).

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
| 200 | Paired; `{"secretHash": ...}` (`protocol.ClaimResponse`) with the hash the TV sent when it requested the code, or `{}` if the code is not bound (which yomi-server from the release after 0.7.0 refuses, see `POST /v1/pair`). Older versions of Yomi Connect answered 204 without a body; `client.ClaimPairing` treats that as an unbound code |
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
- Reachability checks (`POST /v1/servers/{id}/reachability`): 10 per hour per server (every request counts), 20 per hour per source address and 1000 per hour in total (only valid requests from a public IPv4 address within their source's budget count), so one address with many registered servers cannot use up the total.
- Checks of a public address (with `publicPort`) or a custom URL: 10 per hour per server, 20 per hour per source address of the update (IPv6 per /48) and 1000 per hour in total, shared with the daily re-checks and the hourly retries of custom URLs; beyond that the update answers `publicCheck: rate_limited` and the name stays on the LAN IP (a custom URL stays unverified until a later check).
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
| `/remember?server=<origin>&back=<url>` | Sent by a Yomi server after you sign in. `server` must be an `https` origin (normalized: lower-case host, no path, query or fragment, `:443` dropped) of a registered, unblocked server (`api.KnownOrigin`): `https://<id>.<zone>[:<port>]` with the port of its address (the public port while internet access is on and verified), or with its LAN port, whether internet access is off or on (the same registered server either way); a server without a LAN only by its verified public address (its name exists only then); or its custom URL once Connect has verified it ([Custom URLs](#custom-urls)); never `lan.<id>.<zone>`. `back` must be an absolute `https` URL on that same origin with a path. If this browser's list already has the server, the page updates its entry (name, last used) and replaces itself with `back`. A server the list does not have yet is only added after the visitor confirms it: the page shows its name and host with "Remember" and "Don't remember", and both go on to `back`. Anyone can register a server and send a `/remember` link for it, so a silent add would let them put their server at the top of a victim's list ("last used") for the next TV pairing. Without scripts there is a `<noscript>` link "Continue" and nothing is remembered. Anything else gives a 400 page "Yomi Connect does not know this address." without a link to it, so the page cannot send anyone to an arbitrary address; its "Back" button (shown by `pages.js`) goes back in the browser history. Only `server` and `back` are read; other parameters are ignored and never echoed. |

Every page is sent with `Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'` (no inline scripts or styles, no third-party requests), `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff` and `Cache-Control: no-store`.

**In the browser.** `pages.js` (an ES module with `servers.js`) keeps the list of servers this browser used in `localStorage` under `yomi.servers`: at most ten entries `{url, name, lastUsed}`, newest first, only on the visitor's own device. Yomi Connect never sees the list, makes no requests from the scripts, and never learns usernames, passwords or email addresses. The name of a server travels only in the URL fragment (`#name=...`, never sent to any server). The pages store nothing on the server, and Caddy does not log `/p/*` or `/remember*`.

## Custom URLs

A server may give a custom `https://` URL instead of a LAN address (behind its owner's own reverse proxy). Anyone can name any URL, so it only counts as the server's web address for the [Pages](#pages) (the remember pass, and with it the list of servers used before) once Connect has verified it, with the same check as a public address: Connect resolves the host to IPv4 addresses, dials the first public one (never a private, loopback, link-local, CGNAT or other non-public address) on the URL's port, requires a certificate valid for the host, and has `GET /api/v1/connect-proof?nonce=<fresh nonce>` (`Host:` the URL's host, with its port unless 443) sign the nonce with the key the server registered. So the proxy must pass `/api/` through to Yomi, as the TV needs anyway.

- The check runs when the server sets the URL. The same URL set again keeps its result (a failed one is retried after 10 minutes); a different URL, a LAN address or a block clears it.
- The hourly run (with the public-address re-checks) retries unverified custom URLs once an hour, so a proxy that came up later, or a server that set its URL before it listened, is verified within the hour; verified URLs are checked again daily, and a failed check makes them unverified.
- Hosts with only IPv6 addresses cannot be verified (the checks dial IPv4, like the other checks).
- Pairing does not depend on the check: a TV only ever gets the URL of the server that claimed its code.

## Client package

The Go client lives in [yomi-connect-sdk-go](https://github.com/yomiwatch/yomi-connect-sdk-go) (MPL-2.0), together with the shared types, error codes and signing (`protocol`) that this service uses too. `github.com/yomiwatch/yomi-connect-sdk-go/client` is the package that `yomi-server` uses: `client.New(baseURL, privateKey, id)` with `Register`, `PutAddress` (returns a `protocol.AddressResponse`; with `PublicPort` set it connects over IPv4 only, so Connect sees the public IPv4 address), `SetAddress` and `SetCustomURL` (wrappers around `PutAddress` that drop the response), `SetChallenge`, `ClearChallenge`, `CheckReachability` (over IPv4 only, like `PutAddress` with `PublicPort`; returns a `protocol.ReachabilityResponse`), `ClaimPairing` and `Config`. `ClaimPairing` returns a `protocol.ClaimResponse` whose `SecretHash` is empty for unbound codes. Error responses are returned as `*client.Error{Status, Code, Message}`; compare `Code` with the `protocol.Code*` constants, or use `client.IsServerTooOld(err)` for `server_too_old`. Set `Client.APILevel` to send the server's API level. The base URL must be `https://` (plain `http://` only for `localhost`, `127.0.0.1` and `[::1]`, for tests); otherwise every call returns the error that `Client.Err()` reports. The client does not follow redirects.
