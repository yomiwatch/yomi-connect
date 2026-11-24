# yomi-connect

Yomi Connect: the Yomi pairing service (Go). It pairs a TV with a server using a code and gives every server its own address `<id>.s.yomi.watch` with a valid certificate. **No video ever passes through this service**: it only manages pairing codes, DNS records (A records pointing to private IPv4 addresses) and ACME DNS-01 challenges.

- Design (central document): [yomi-server/docs/superpowers/specs/2026-11-21-yomi-design.md](https://github.com/yomiwatch/yomi-server/blob/main/docs/superpowers/specs/2026-11-21-yomi-design.md)
- Server: [yomi-server](https://github.com/yomiwatch/yomi-server)
- TV app: [yomi-app](https://github.com/yomiwatch/yomi-app)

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

## Docker and Caddy

`deploy/` contains a `compose.yaml` that puts Caddy (automatic Let's Encrypt certificate for `connect.yomi.watch`) in front of the service.

```sh
cd deploy
export CLOUDFLARE_API_TOKEN=... CLOUDFLARE_ZONE_ID=... TMDB_KEY=...
docker compose up -d --build
```

The compose network has a fixed subnet (`172.30.0.0/24`); it is listed in `YOMI_CONNECT_TRUSTED_PROXIES`, so the real client IP from Caddy's `X-Forwarded-For` is used for rate limits. The database lives in the `data` volume. Note: if the host exposes port 443 via IPv6 or Docker's userland proxy, Caddy may see a gateway IP instead of the client IP (which affects the per-IP limits); publish the ports so that the real client IP reaches Caddy. Make sure `connect.yomi.watch` points to the host and ports 80/443 are open.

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
