# Yomi Connect Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Yomi pairing service: servers register with their own key pair, get an address `<id>.s.yomi.watch` that points to their LAN IP, can set DNS-01 records for Let's Encrypt, and TVs pair with a server using a 6-character code. Plus a Go client package used by `yomi-server`.

**Architecture:** One Go module `github.com/yomiwatch/yomi-connect`. Public packages `protocol` (types, signing/verification, validation) and `client` (used by yomi-server). Internal packages for storage (SQLite), DNS (interface + memory + Cloudflare), pairing codes (in memory), rate limiting and the HTTP API. `cmd/yomi-connect` starts the service; it runs behind Caddy (TLS via Let's Encrypt) at `https://connect.yomi.watch`.

**Tech Stack:** Go ≥ 1.23 (`net/http` ServeMux with method patterns, `crypto/ed25519`, `log/slog`), `modernc.org/sqlite` (pure Go), Cloudflare API v4 via `net/http` (no SDK). No other dependencies.

**Spec:** `/Users/jesse/dev/yomi/yomi-server/docs/superpowers/specs/2026-11-21-yomi-design.md` (sections "3. Pairing service", "Public product", "TV trial results").

## Global Constraints

- Module: `github.com/yomiwatch/yomi-connect`; Go ≥ 1.23; only external dependency: `modernc.org/sqlite`.
- **No video ever** passes through this service.
- Server addresses: `<id>.s.yomi.watch`; `id` = 10 characters from `abcdefghijkmnpqrstuvwxyz23456789` (lower case, without `l`, `o`, `0`, `1`). The zone (`s.yomi.watch`) comes from configuration.
- DNS A records only to **private IPv4**: `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`. Everything else (public, loopback, link-local, IPv6) → 400.
- "Custom URL": only `https://` URLs, without path/query, host not under our own zone.
- Pairing code: 6 characters from `ABCDEFGHJKMNPQRSTUVWXYZ23456789` (no `0 O 1 I L`), displayed as `K7P 4QX`, input case-insensitive, spaces ignored. Valid for **10 minutes**, can be claimed once.
- Signing: Ed25519. Message = `METHOD + "\n" + PATH + "\n" + TS + "\n" + hex(sha256(body))`. Header: `Authorization: Yomi-Sig id=<id>,ts=<unix>,sig=<base64url without padding>`. Maximum clock skew **300 s**.
- Errors as JSON `{"error": "<English message>", "code": "<snake_case_code>"}` with an appropriate status; `code` is one of the `protocol.Code*` constants so clients can translate it. (Originally `{"fout": "<Dutch text>"}`; changed when the project switched to English.)
- CORS: the TV's pairing endpoints (`POST /v1/pair`, `GET /v1/pair/{token}`) are open to the origins from configuration (default `*`). Other endpoints need no CORS (server-to-service).
- Rate limits (per IP unless stated otherwise): register 5/hour, request pairing code 30/hour, poll 120/min, claim 10/min per server, ACME 20/hour per server.

## Review Focus

- **Reuse or guessing of pairing codes:** a claimed or expired code must not work again; wrong codes must run into rate limits. → Task 5 and 7.
- **Address pointing to anything other than a private IPv4** (`127.0.0.1`, `169.254.x.x`, `8.8.8.8`, `::1`, `192.168.1.300`): 400 and no DNS change. → Task 2 and 7.
- **DNS provider fails** (Cloudflare 5xx/timeout): 502 for the caller, and the stored state does not run ahead of DNS. → Task 3 and 7.
- **Signature with a different body/path/too old a time, or from another server id**: 401. → Task 1 and 7.
- **TV polls with an unknown, expired or already-fetched token**: 404 / 410 / 200 consistently; after a successful claim the TV gets the address, even if the server changes its address in the meantime (the address at the time of the claim counts). → Task 5 and 7.

---

### Task 0: Preparation

- [ ] **Step 1:** Update Go: `brew upgrade go`; Expected: `go version` ≥ `go1.23`.
- [ ] **Step 2:** In `/Users/jesse/dev/yomi/yomi-connect`: `go mod init github.com/yomiwatch/yomi-connect`, `.gitignore` with `/yomi-connect` and `*.db`.
- [ ] **Step 3:** Owner (no code): DNS for `yomi.watch` at a provider with an API; for Cloudflare an API token with *Zone → DNS → Edit* for that zone, plus the zone ID. Later: Public Suffix List request for `s.yomi.watch` (see spec).
- [ ] **Step 4: Commit** `git add -A && git commit -m "Go module"`

### Task 1: Protocol — types and signing

**Files:** Create `protocol/protocol.go`, `protocol/sig.go`; Test `protocol/sig_test.go`

**Interfaces — Produces:**
- `func SignRequest(priv ed25519.PrivateKey, id, method, path string, ts time.Time, body []byte) string` → value for the `Authorization` header.
- `func ParseAuth(header string) (id string, ts int64, sig []byte, err error)`
- `func VerifyRequest(pub ed25519.PublicKey, method, path string, ts int64, body, sig []byte, now time.Time) error` — error on an invalid signature or `|now-ts| > 300s`.
- Types (JSON fields in parentheses): `RegisterRequest{PublicKey string ("publicKey", base64url)}`, `RegisterResponse{ID, Hostname string}`, `AddressRequest{LANIP string ("lanIP"), Port int ("port"), CustomURL string ("customURL")}` (either LANIP+Port or CustomURL), `ChallengeRequest{Value string}`, `PairStartResponse{Code, PollToken string; ExpiresAt time.Time}`, `PairPollResponse{ServerURL string ("serverURL")}`, `ClaimRequest{Code string}`, `ConfigResponse{TMDBKey string ("tmdbKey")}`, `ErrorResponse{Message string ("error"), Code string ("code")}` (originally `ErrorResponse{Fout string ("fout")}`).

- [ ] **Step 1: Write the failing tests** — `TestSignVerifyRoundtrip` (sign → parse → verify ok); `TestVerifyRejectsTamperedBody`, `TestVerifyRejectsOtherPath`, `TestVerifyRejectsOtherKey` (all error); `TestVerifyRejectsClockSkew` (ts = now-301s → error; now-299s → ok); `TestParseAuthRejectsGarbage` (`"Bearer x"`, `"Yomi-Sig id=a"` → error).
- [ ] **Step 2: Run** `go test ./protocol/` — Expected: FAIL (undefined).
- [ ] **Step 3: Implement** according to the Global Constraints (message, header, base64url without padding).
- [ ] **Step 4: Run** `go test ./protocol/` — Expected: PASS.
- [ ] **Step 5: Commit** `git commit -am "protocol: types and Ed25519 signing"` (`git add` new files first).

### Task 2: Validation, ids and codes

**Files:** Create `protocol/validate.go`, `internal/ids/ids.go`; Test `protocol/validate_test.go`, `internal/ids/ids_test.go`

**Interfaces — Produces:**
- `func ValidPrivateIPv4(s string) bool`
- `func ValidCustomURL(raw, zone string) error`
- `func NormalizeCode(s string) (string, bool)` — `" k7p 4qx "` → `"K7P4QX", true`; wrong length/characters → `false`.
- `func FormatCode(c string) string` — `"K7P4QX"` → `"K7P 4QX"`.
- `ids.NewServerID() string` (10 characters, alphabet from Global Constraints), `ids.NewCode() string` (6 characters), `ids.NewToken() string` (32 random bytes, base64url).

- [ ] **Step 1: Write the failing tests** — table test `ValidPrivateIPv4`: true for `10.1.2.3`, `172.16.0.1`, `172.31.255.255`, `192.168.2.6`; false for `172.32.0.1`, `127.0.0.1`, `169.254.1.1`, `8.8.8.8`, `::1`, `192.168.1.300`, `""`. `ValidCustomURL`: ok `https://media.mydomain.example`, `https://media.mydomain.example:8443`; error `http://…`, `https://x.nl/path`, `https://abc.s.yomi.watch` (zone `s.yomi.watch`), `https://user@x.nl`. `NormalizeCode`/`FormatCode` as above, plus `"K7P4Q0"` → false. `ids`: 1000× `NewServerID` → length 10, only alphabet characters, no duplicates; `NewCode` length 6 and only code alphabet.
- [ ] **Step 2: Run** `go test ./...` — Expected: FAIL.
- [ ] **Step 3: Implement** (`crypto/rand`; `net/netip` for IPs; `net/url` for URLs).
- [ ] **Step 4: Run** `go test ./...` — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "validation, ids and pairing codes"`

### Task 3: DNS — interface, memory and Cloudflare

**Files:** Create `internal/dns/dns.go`, `internal/dns/memory.go`, `internal/dns/cloudflare.go`; Test `internal/dns/memory_test.go`, `internal/dns/cloudflare_test.go`

**Interfaces — Produces:**
```go
type Provider interface {
    SetA(ctx context.Context, name, ip string) error            // creates or replaces
    SetTXT(ctx context.Context, name, value string) error       // adds (multiple values possible)
    DeleteTXT(ctx context.Context, name, value string) error    // only this value
}
func NewMemory() *Memory                       // + A(name) string, TXT(name) []string for tests
func NewCloudflare(token, zoneID string, baseURL string) *Cloudflare // empty baseURL → "https://api.cloudflare.com/client/v4"
```
Cloudflare: `GET /zones/{zone}/dns_records?type=A&name={name}` → existing record `PUT`, otherwise `POST`; TTL 60, `proxied:false`. TXT: `POST` with `type:"TXT"`; delete: look up `type=TXT&name=…&content=…` and `DELETE /zones/{zone}/dns_records/{id}`. Header `Authorization: Bearer <token>`. `success:false` or status ≥ 400 → error containing the Cloudflare error message. 10 s timeout per request.

- [ ] **Step 1: Write the failing tests** — Memory: SetA replaces; SetTXT two values; DeleteTXT removes only the given value. Cloudflare with an `httptest.Server` as fake API: `TestCloudflareSetACreates` (no existing record → POST with correct JSON and Bearer header), `TestCloudflareSetAUpdates` (existing → PUT to `/dns_records/{id}`), `TestCloudflareTXTAddDelete`, `TestCloudflareErrorSurfaces` (fake API responds 500 with `{"success":false,"errors":[{"message":"broken"}]}` → error contains "broken").
- [ ] **Step 2: Run** `go test ./internal/dns/` — Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "dns: interface, memory and Cloudflare"`

### Task 4: Storage (SQLite)

**Files:** Create `internal/store/store.go`; Test `internal/store/store_test.go`

**Interfaces — Produces:**
```go
type Server struct { ID string; PublicKey ed25519.PublicKey; LANIP string; Port int; CustomURL string; CreatedAt time.Time }
func Open(path string) (*Store, error)            // ":memory:" allowed; creates the servers table
func (s *Store) CreateServer(ctx, id string, pub ed25519.PublicKey) error   // ErrExists on duplicate id
func (s *Store) GetServer(ctx, id string) (Server, error)                  // ErrNotFound
func (s *Store) SetAddress(ctx, id, lanIP string, port int, customURL string) error
func (s *Store) Close() error
func (srv Server) URL(zone string) string // CustomURL if set, else "https://<id>.<zone>:<port>"; "" if nothing set
```

- [ ] **Step 1: Write the failing tests** — create and read (key comes back identical), duplicate id → `ErrExists`, unknown → `ErrNotFound`, `SetAddress` and `URL` for both variants and for "nothing set".
- [ ] **Step 2: Run** `go test ./internal/store/` — Expected: FAIL.
- [ ] **Step 3: Implement** with `database/sql` + `modernc.org/sqlite` (`go get modernc.org/sqlite`).
- [ ] **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "store: servers in SQLite"`

### Task 5: Pairing codes (in memory)

**Files:** Create `internal/pairing/pairing.go`; Test `internal/pairing/pairing_test.go`

**Interfaces — Produces:**
```go
func New(now func() time.Time) *Manager
func (m *Manager) Start() (code, pollToken string, expires time.Time) // unique code among active codes
func (m *Manager) Claim(code, serverURL string) error                 // ErrUnknown, ErrExpired, ErrClaimed
func (m *Manager) Poll(pollToken string) (serverURL string, err error) // ErrPending, ErrUnknown, ErrExpired
```
Valid for 10 min. After a successful `Poll` with an address, the token stays retrievable for 1 more minute (same response), then `ErrUnknown`. Expired items are cleaned up on every call.

- [ ] **Step 1: Write the failing tests** (fake clock) — start → poll `ErrPending`; claim → poll returns URL; second claim of same code → `ErrClaimed`; claim after 10 min + 1 s → `ErrExpired`; poll unknown token → `ErrUnknown`; codes from 500 concurrent starts are unique; claim is case-insensitive via `NormalizeCode` before the call (tested in Task 7).
- [ ] **Step 2: Run** `go test ./internal/pairing/` — Expected: FAIL.
- [ ] **Step 3: Implement** (mutex, map code→item, map token→item).
- [ ] **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "pairing: pairing codes"`

### Task 6: Rate limiting

**Files:** Create `internal/ratelimit/ratelimit.go`; Test `internal/ratelimit/ratelimit_test.go`

**Interfaces — Produces:** `func New(limit int, per time.Duration, now func() time.Time) *Limiter`, `func (l *Limiter) Allow(key string) bool` (fixed window per key; old keys cleaned up).

- [ ] **Step 1: Write the failing tests** — 5/hour: 5× true, 6th false; after 1 hour true again; keys independent.
- [ ] **Step 2: Run** — Expected: FAIL. **Step 3: Implement.** **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "ratelimit"`

### Task 7: HTTP API and client package

**Files:** Create `internal/api/api.go`, `internal/api/auth.go`, `client/client.go`; Test `internal/api/api_test.go` (uses `client` against an `httptest.Server`)

**Interfaces:**
- Consumes: Task 1–6.
- Produces:
```go
// api
type Config struct { Zone string; TMDBKey string; AllowedOrigins []string; TrustedProxies []netip.Prefix; Now func() time.Time }
func New(cfg Config, st *store.Store, d dns.Provider, p *pairing.Manager) http.Handler
// client
func New(baseURL string, priv ed25519.PrivateKey, id string) *Client // id "" before registration
func (c *Client) Register(ctx) (protocol.RegisterResponse, error)    // sets c.ID
func (c *Client) SetAddress(ctx, lanIP string, port int) error
func (c *Client) SetCustomURL(ctx, url string) error
func (c *Client) SetChallenge(ctx, value string) error
func (c *Client) ClearChallenge(ctx, value string) error
func (c *Client) ClaimPairing(ctx, code string) error
func (c *Client) Config(ctx) (protocol.ConfigResponse, error)
// errors: *client.Error{Status int, Code string, Message string} (originally {Status int, Fout string})
```

Routes:
| Route | Auth | Behaviour |
|---|---|---|
| `POST /v1/servers` | – | public key → new id; 201 `RegisterResponse` (`hostname` = `<id>.<zone>`); invalid key 400 |
| `PUT /v1/servers/{id}/address` | sig, id must match | LANIP+Port → `ValidPrivateIPv4`, port 1–65535, first `dns.SetA("<id>.<zone>")`, on DNS error 502 and **do not** store; or CustomURL → `ValidCustomURL`, store only. 204 |
| `PUT /v1/servers/{id}/acme-challenge` | sig | `dns.SetTXT("_acme-challenge.<id>.<zone>", value)`; 204; DNS error 502 |
| `DELETE /v1/servers/{id}/acme-challenge` | sig | `DeleteTXT`, body `ChallengeRequest`; 204 |
| `POST /v1/pair` | – (CORS) | 201 `PairStartResponse` (code unformatted) |
| `GET /v1/pair/{token}` | – (CORS) | 202 `{}` pending · 200 `PairPollResponse` · 410 expired · 404 unknown |
| `POST /v1/pair/claim` | sig | `NormalizeCode`; the server must have an address (otherwise 409 "set an address first"; later changed to 412 `no_address`); `Claim(code, server.URL(zone))`; 204 · 404 unknown · 410 expired · 409 already claimed |
| `GET /v1/config` | sig | 200 `ConfigResponse` |
| `OPTIONS *` | – | CORS preflight for the pair routes |

Auth middleware: `ParseAuth`, look up the server (unknown → 401), id in header == `{id}` in path (otherwise 403), `VerifyRequest` with `cfg.Now()` (error → 401). Body max 64 KB (413). Rate limits from Global Constraints (429). Client IP: `X-Forwarded-For` (last value) only if `RemoteAddr` is within `Config.TrustedProxies` (default loopback), otherwise `RemoteAddr`. Test: `TestClientIPFromTrustedProxy` (a request from 127.0.0.1 with `X-Forwarded-For: 203.0.113.9` counts for 203.0.113.9; from an untrusted address the header does not count).

- [ ] **Step 1: Write the failing tests** — with `dns.NewMemory()`, `store.Open(":memory:")`, fake clock:
  - `TestRegisterAndSetAddress`: register → `SetAddress("192.168.2.6", 8443)` → memory DNS has A `<id>.s.yomi.watch` = `192.168.2.6`.
  - `TestSetAddressRejectsPublicIP`: `8.8.8.8` → `*client.Error{Status:400}`, DNS unchanged.
  - `TestSetAddressDNSFailure`: provider that always fails → 502; afterwards `GetServer` still has no LANIP.
  - `TestSignatureFromOtherServer`: client A signs a request for server B's path → 403; wrong key → 401; clock +301 s → 401.
  - `TestPairingFlow`: TV `POST /v1/pair` (plain `http.Post`) → server `ClaimPairing` (the real code in "k7p 4qx" style, lower case with a space) → TV `GET /v1/pair/{token}` → 200 with `https://<id>.s.yomi.watch:8443`.
  - `TestClaimWithoutAddress` → 409; `TestClaimTwice` → 409; `TestClaimExpired` (clock +11 min) → 410; `TestPollUnknown` → 404.
  - `TestPairCORS`: `OPTIONS /v1/pair` with `Origin: https://yomiwatch.github.io` → `Access-Control-Allow-Origin` present.
  - `TestRegisterRateLimit`: 6th registration from the same IP within the hour → 429.
  - `TestACMEChallenge`: set → TXT present; clear → gone.
  - `TestConfigReturnsTMDBKey`.
- [ ] **Step 2: Run** `go test ./...` — Expected: FAIL.
- [ ] **Step 3: Implement** `internal/api` and `client`.
- [ ] **Step 4: Run** `go test ./...` — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "api and client"`

### Task 8: Program, Docker and documentation

**Files:** Create `cmd/yomi-connect/main.go`, `Dockerfile`, `deploy/Caddyfile`, `deploy/compose.yaml`, Modify `README.md`

Configuration via environment variables: `YOMI_CONNECT_ADDR` (default `:8080`), `YOMI_CONNECT_DB` (default `yomi-connect.db`), `YOMI_CONNECT_ZONE` (default `s.yomi.watch`), `YOMI_CONNECT_ORIGINS` (comma-separated, default `*`), `YOMI_CONNECT_TRUSTED_PROXIES` (comma-separated CIDRs, default `127.0.0.0/8,::1/128`), `YOMI_DNS` (`memory` | `cloudflare`, default `memory`), `CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_ZONE_ID`, `TMDB_KEY`. If a token/zone ID is missing with `cloudflare` → exit with a clear message. Logging with `log/slog` (JSON). Graceful shutdown on SIGTERM.

- [ ] **Step 1:** `main.go` and a multi-stage `Dockerfile` (`golang:1.23` → `gcr.io/distroless/static`, `CGO_ENABLED=0`).
- [ ] **Step 2: Verify** `go build ./... && YOMI_DNS=memory go run ./cmd/yomi-connect &` and `curl -s -X POST localhost:8080/v1/pair` — Expected: JSON with `code` (6 characters) and `pollToken`.
- [ ] **Step 3: Verify** `docker build -t yomi-connect .` — Expected: build succeeds.
- [ ] **Step 4:** `deploy/Caddyfile` (`connect.yomi.watch { reverse_proxy yomi-connect:8080 }`, automatic Let's Encrypt) and `deploy/compose.yaml` (services `caddy` (image `caddy:2`, ports 80/443, volumes for data/config) and `yomi-connect` (own image, volume for the database, `YOMI_CONNECT_TRUSTED_PROXIES` = the compose network)). Verify: `docker compose -f deploy/compose.yaml config` — Expected: no errors.
- [ ] **Step 5:** README: what the service does, configuration, running locally/Docker, behind Caddy at `connect.yomi.watch` (see `deploy/`), setting up the DNS provider, Public Suffix List request for `s.yomi.watch`.
- [ ] **Step 6: Commit** `git add -A && git commit -m "yomi-connect: program, Docker, Caddy and README"`
