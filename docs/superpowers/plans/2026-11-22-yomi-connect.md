# Yomi Connect Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** De koppeldienst van Yomi: servers registreren met een eigen sleutelpaar, krijgen een adres `<id>.s.yomi.watch` dat naar hun LAN-IP wijst, kunnen DNS-01-records zetten voor Let's Encrypt, en tv's koppelen zich aan een server met een 6-tekencode. Plus een Go-clientpakket dat `yomi-server` gebruikt.

**Architecture:** Eén Go-module `github.com/flowan/yomi-connect`. Publieke pakketten `protocol` (typen, ondertekenen/verifiëren, validatie) en `client` (gebruikt door yomi-server). Interne pakketten voor opslag (SQLite), DNS (interface + geheugen + Cloudflare), koppelcodes (in geheugen), rate limiting en de HTTP-API. `cmd/yomi-connect` start de dienst; draait achter Caddy (TLS via Let's Encrypt) op `https://connect.yomi.watch`.

**Tech Stack:** Go ≥ 1.23 (`net/http` ServeMux met methode-patronen, `crypto/ed25519`, `log/slog`), `modernc.org/sqlite` (pure Go), Cloudflare API v4 via `net/http` (geen SDK). Geen andere afhankelijkheden.

**Spec:** `/Users/jesse/dev/yomi/yomi-server/docs/superpowers/specs/2026-11-21-yomi-design.md` (secties "3. Koppeldienst", "Publiek product", "Resultaten tv-proef").

## Global Constraints

- Module: `github.com/flowan/yomi-connect`; Go ≥ 1.23; enige externe afhankelijkheid: `modernc.org/sqlite`.
- Er gaat **nooit video** door deze dienst.
- Serveradressen: `<id>.s.yomi.watch`; `id` = 10 tekens uit `abcdefghijkmnpqrstuvwxyz23456789` (kleine letters, zonder `l`, `o`, `0`, `1`). De zone (`s.yomi.watch`) komt uit configuratie.
- DNS A-records alleen naar **privé-IPv4**: `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`. Al het andere (publiek, loopback, link-local, IPv6) → 400.
- "Eigen adres": alleen `https://`-URL's, zonder pad/query, host niet onder de eigen zone.
- Koppelcode: 6 tekens uit `ABCDEFGHJKMNPQRSTUVWXYZ23456789` (geen `0 O 1 I L`), weergave `K7P 4QX`, invoer hoofdletter-ongevoelig, spaties genegeerd. Geldig **10 minuten**, eenmalig te claimen.
- Ondertekening: Ed25519. Bericht = `METHOD + "\n" + PATH + "\n" + TS + "\n" + hex(sha256(body))`. Header: `Authorization: Yomi-Sig id=<id>,ts=<unix>,sig=<base64url zonder padding>`. Klokverschil max **300 s**.
- Fouten als JSON `{"fout": "<tekst>"}` met passende status; Nederlandse teksten.
- CORS: de koppel-eindpunten voor de tv (`POST /v1/pair`, `GET /v1/pair/{token}`) staan open voor de herkomsten uit configuratie (standaard `*`). Andere eindpunten hebben geen CORS nodig (server-naar-dienst).
- Rate limits (per IP tenzij anders): registreren 5/uur, koppelcode aanvragen 30/uur, pollen 120/min, claimen 10/min per server, ACME 20/uur per server.

## Review Focus

- **Hergebruik of raden van koppelcodes:** een geclaimde of verlopen code mag niet nog eens werken; foute codes moeten tegen rate limits aanlopen. → Task 5 en 7.
- **Adres naar iets anders dan een privé-IPv4** (`127.0.0.1`, `169.254.x.x`, `8.8.8.8`, `::1`, `192.168.1.300`): 400 en geen DNS-wijziging. → Task 2 en 7.
- **DNS-provider faalt** (Cloudflare 5xx/time-out): 502 voor de aanvrager, en de opgeslagen staat loopt niet voor op DNS. → Task 3 en 7.
- **Ondertekening met ander lichaam/pad/te oude tijd, of van een andere server-id**: 401. → Task 1 en 7.
- **Tv pollt met onbekend, verlopen of al-opgehaald token**: 404 / 410 / 200 consistent; na een geslaagde claim krijgt de tv het adres, ook als de server intussen zijn adres wijzigt (het adres op het moment van claimen telt). → Task 5 en 7.

---

### Task 0: Voorbereiding

- [ ] **Step 1:** Go bijwerken: `brew upgrade go`; Expected: `go version` ≥ `go1.23`.
- [ ] **Step 2:** In `/Users/jesse/dev/yomi/yomi-connect`: `go mod init github.com/flowan/yomi-connect`, `.gitignore` met `/yomi-connect` en `*.db`.
- [ ] **Step 3:** Eigenaar (geen code): DNS van `yomi.watch` bij een provider met API; voor Cloudflare een API-token met *Zone → DNS → Edit* voor die zone, plus de zone-ID. Later: Public Suffix List-aanvraag voor `s.yomi.watch` (zie spec).
- [ ] **Step 4: Commit** `git add -A && git commit -m "Go-module"`

### Task 1: Protocol — typen en ondertekening

**Files:** Create `protocol/protocol.go`, `protocol/sig.go`; Test `protocol/sig_test.go`

**Interfaces — Produces:**
- `func SignRequest(priv ed25519.PrivateKey, id, method, path string, ts time.Time, body []byte) string` → waarde voor de `Authorization`-header.
- `func ParseAuth(header string) (id string, ts int64, sig []byte, err error)`
- `func VerifyRequest(pub ed25519.PublicKey, method, path string, ts int64, body, sig []byte, now time.Time) error` — fout bij ongeldige handtekening of `|now-ts| > 300s`.
- Typen (JSON-velden tussen haakjes): `RegisterRequest{PublicKey string ("publicKey", base64url)}`, `RegisterResponse{ID, Hostname string}`, `AddressRequest{LANIP string ("lanIP"), Port int ("port"), CustomURL string ("customURL")}` (óf LANIP+Port óf CustomURL), `ChallengeRequest{Value string}`, `PairStartResponse{Code, PollToken string; ExpiresAt time.Time}`, `PairPollResponse{ServerURL string ("serverURL")}`, `ClaimRequest{Code string}`, `ConfigResponse{TMDBKey string ("tmdbKey")}`, `ErrorResponse{Fout string ("fout")}`.

- [ ] **Step 1: Write the failing tests** — `TestSignVerifyRoundtrip` (sign → parse → verify ok); `TestVerifyRejectsTamperedBody`, `TestVerifyRejectsOtherPath`, `TestVerifyRejectsOtherKey` (allemaal error); `TestVerifyRejectsClockSkew` (ts = now-301s → error; now-299s → ok); `TestParseAuthRejectsGarbage` (`"Bearer x"`, `"Yomi-Sig id=a"` → error).
- [ ] **Step 2: Run** `go test ./protocol/` — Expected: FAIL (undefined).
- [ ] **Step 3: Implement** volgens Global Constraints (bericht, header, base64url zonder padding).
- [ ] **Step 4: Run** `go test ./protocol/` — Expected: PASS.
- [ ] **Step 5: Commit** `git commit -am "protocol: typen en Ed25519-ondertekening"` (nieuwe bestanden eerst `git add`).

### Task 2: Validatie, id's en codes

**Files:** Create `protocol/validate.go`, `internal/ids/ids.go`; Test `protocol/validate_test.go`, `internal/ids/ids_test.go`

**Interfaces — Produces:**
- `func ValidPrivateIPv4(s string) bool`
- `func ValidCustomURL(raw, zone string) error`
- `func NormalizeCode(s string) (string, bool)` — `" k7p 4qx "` → `"K7P4QX", true`; verkeerde lengte/tekens → `false`.
- `func FormatCode(c string) string` — `"K7P4QX"` → `"K7P 4QX"`.
- `ids.NewServerID() string` (10 tekens, alfabet uit Global Constraints), `ids.NewCode() string` (6 tekens), `ids.NewToken() string` (32 bytes random, base64url).

- [ ] **Step 1: Write the failing tests** — tabeltest `ValidPrivateIPv4`: true voor `10.1.2.3`, `172.16.0.1`, `172.31.255.255`, `192.168.2.6`; false voor `172.32.0.1`, `127.0.0.1`, `169.254.1.1`, `8.8.8.8`, `::1`, `192.168.1.300`, `""`. `ValidCustomURL`: ok `https://media.mijndomein.nl`, `https://media.mijndomein.nl:8443`; fout `http://…`, `https://x.nl/pad`, `https://abc.s.yomi.watch` (zone `s.yomi.watch`), `https://user@x.nl`. `NormalizeCode`/`FormatCode` zoals hierboven, plus `"K7P4Q0"` → false. `ids`: 1000× `NewServerID` → lengte 10, alleen alfabet-tekens, geen dubbelen; `NewCode` lengte 6 en alleen code-alfabet.
- [ ] **Step 2: Run** `go test ./...` — Expected: FAIL.
- [ ] **Step 3: Implement** (`crypto/rand`; `net/netip` voor IP's; `net/url` voor URL's).
- [ ] **Step 4: Run** `go test ./...` — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "validatie, id's en koppelcodes"`

### Task 3: DNS — interface, geheugen en Cloudflare

**Files:** Create `internal/dns/dns.go`, `internal/dns/memory.go`, `internal/dns/cloudflare.go`; Test `internal/dns/memory_test.go`, `internal/dns/cloudflare_test.go`

**Interfaces — Produces:**
```go
type Provider interface {
    SetA(ctx context.Context, name, ip string) error            // maakt of vervangt
    SetTXT(ctx context.Context, name, value string) error       // voegt toe (meerdere waarden mogelijk)
    DeleteTXT(ctx context.Context, name, value string) error    // alleen deze waarde
}
func NewMemory() *Memory                       // + A(name) string, TXT(name) []string voor tests
func NewCloudflare(token, zoneID string, baseURL string) *Cloudflare // baseURL leeg → "https://api.cloudflare.com/client/v4"
```
Cloudflare: `GET /zones/{zone}/dns_records?type=A&name={name}` → bestaand record `PUT`, anders `POST`; TTL 60, `proxied:false`. TXT: `POST` met `type:"TXT"`; delete: zoek `type=TXT&name=…&content=…` en `DELETE /zones/{zone}/dns_records/{id}`. Header `Authorization: Bearer <token>`. `success:false` of status ≥ 400 → error met de Cloudflare-foutmelding. Time-out 10 s per verzoek.

- [ ] **Step 1: Write the failing tests** — Memory: SetA vervangt; SetTXT twee waarden; DeleteTXT verwijdert alleen de gegeven waarde. Cloudflare met `httptest.Server` als nep-API: `TestCloudflareSetACreates` (geen bestaand record → POST met juiste JSON en Bearer-header), `TestCloudflareSetAUpdates` (bestaand → PUT naar `/dns_records/{id}`), `TestCloudflareTXTAddDelete`, `TestCloudflareErrorSurfaces` (nep-API antwoordt 500 met `{"success":false,"errors":[{"message":"kapot"}]}` → error bevat "kapot").
- [ ] **Step 2: Run** `go test ./internal/dns/` — Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "dns: interface, geheugen en Cloudflare"`

### Task 4: Opslag (SQLite)

**Files:** Create `internal/store/store.go`; Test `internal/store/store_test.go`

**Interfaces — Produces:**
```go
type Server struct { ID string; PublicKey ed25519.PublicKey; LANIP string; Port int; CustomURL string; CreatedAt time.Time }
func Open(path string) (*Store, error)            // ":memory:" toegestaan; maakt tabel servers aan
func (s *Store) CreateServer(ctx, id string, pub ed25519.PublicKey) error   // ErrExists bij dubbele id
func (s *Store) GetServer(ctx, id string) (Server, error)                  // ErrNotFound
func (s *Store) SetAddress(ctx, id, lanIP string, port int, customURL string) error
func (s *Store) Close() error
func (srv Server) URL(zone string) string // CustomURL als gezet, anders "https://<id>.<zone>:<port>"; "" als niets gezet
```

- [ ] **Step 1: Write the failing tests** — aanmaken en lezen (sleutel komt identiek terug), dubbele id → `ErrExists`, onbekend → `ErrNotFound`, `SetAddress` en `URL` voor beide varianten en voor "niets gezet".
- [ ] **Step 2: Run** `go test ./internal/store/` — Expected: FAIL.
- [ ] **Step 3: Implement** met `database/sql` + `modernc.org/sqlite` (`go get modernc.org/sqlite`).
- [ ] **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "store: servers in SQLite"`

### Task 5: Koppelcodes (in geheugen)

**Files:** Create `internal/pairing/pairing.go`; Test `internal/pairing/pairing_test.go`

**Interfaces — Produces:**
```go
func New(now func() time.Time) *Manager
func (m *Manager) Start() (code, pollToken string, expires time.Time) // unieke code onder actieve codes
func (m *Manager) Claim(code, serverURL string) error                 // ErrUnknown, ErrExpired, ErrClaimed
func (m *Manager) Poll(pollToken string) (serverURL string, err error) // ErrPending, ErrUnknown, ErrExpired
```
Geldigheid 10 min. Na een geslaagde `Poll` met adres blijft het token nog 1 min opvraagbaar (zelfde antwoord), daarna `ErrUnknown`. Verlopen items worden bij elke aanroep opgeruimd.

- [ ] **Step 1: Write the failing tests** (nepklok) — start → poll `ErrPending`; claim → poll geeft URL; tweede claim zelfde code → `ErrClaimed`; claim na 10 min + 1 s → `ErrExpired`; poll onbekend token → `ErrUnknown`; codes van 500 gelijktijdige starts zijn uniek; claim is hoofdletter-ongevoelig via `NormalizeCode` vóór de aanroep (test in Task 7).
- [ ] **Step 2: Run** `go test ./internal/pairing/` — Expected: FAIL.
- [ ] **Step 3: Implement** (mutex, map code→item, map token→item).
- [ ] **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "pairing: koppelcodes"`

### Task 6: Rate limiting

**Files:** Create `internal/ratelimit/ratelimit.go`; Test `internal/ratelimit/ratelimit_test.go`

**Interfaces — Produces:** `func New(limit int, per time.Duration, now func() time.Time) *Limiter`, `func (l *Limiter) Allow(key string) bool` (vast venster per sleutel; oude sleutels opgeruimd).

- [ ] **Step 1: Write the failing tests** — 5/uur: 5× true, 6e false; na 1 uur weer true; sleutels onafhankelijk.
- [ ] **Step 2: Run** — Expected: FAIL. **Step 3: Implement.** **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "ratelimit"`

### Task 7: HTTP-API en clientpakket

**Files:** Create `internal/api/api.go`, `internal/api/auth.go`, `client/client.go`; Test `internal/api/api_test.go` (gebruikt `client` tegen `httptest.Server`)

**Interfaces:**
- Consumes: Task 1–6.
- Produces:
```go
// api
type Config struct { Zone string; TMDBKey string; AllowedOrigins []string; TrustedProxies []netip.Prefix; Now func() time.Time }
func New(cfg Config, st *store.Store, d dns.Provider, p *pairing.Manager) http.Handler
// client
func New(baseURL string, priv ed25519.PrivateKey, id string) *Client // id "" vóór registratie
func (c *Client) Register(ctx) (protocol.RegisterResponse, error)    // zet c.ID
func (c *Client) SetAddress(ctx, lanIP string, port int) error
func (c *Client) SetCustomURL(ctx, url string) error
func (c *Client) SetChallenge(ctx, value string) error
func (c *Client) ClearChallenge(ctx, value string) error
func (c *Client) ClaimPairing(ctx, code string) error
func (c *Client) Config(ctx) (protocol.ConfigResponse, error)
// fouten: *client.Error{Status int, Fout string}
```

Routes:
| Route | Auth | Gedrag |
|---|---|---|
| `POST /v1/servers` | – | publieke sleutel → nieuw id; 201 `RegisterResponse` (`hostname` = `<id>.<zone>`); ongeldige sleutel 400 |
| `PUT /v1/servers/{id}/address` | sig, id moet overeenkomen | LANIP+Port → `ValidPrivateIPv4`, port 1–65535, eerst `dns.SetA("<id>.<zone>")`, bij DNS-fout 502 en **niet** opslaan; of CustomURL → `ValidCustomURL`, alleen opslaan. 204 |
| `PUT /v1/servers/{id}/acme-challenge` | sig | `dns.SetTXT("_acme-challenge.<id>.<zone>", value)`; 204; DNS-fout 502 |
| `DELETE /v1/servers/{id}/acme-challenge` | sig | `DeleteTXT`, body `ChallengeRequest`; 204 |
| `POST /v1/pair` | – (CORS) | 201 `PairStartResponse` (code ongeformatteerd) |
| `GET /v1/pair/{token}` | – (CORS) | 202 `{}` pending · 200 `PairPollResponse` · 410 verlopen · 404 onbekend |
| `POST /v1/pair/claim` | sig | `NormalizeCode`; server moet een adres hebben (anders 409 "Stel eerst een adres in"); `Claim(code, server.URL(zone))`; 204 · 404 onbekend · 410 verlopen · 409 al geclaimd |
| `GET /v1/config` | sig | 200 `ConfigResponse` |
| `OPTIONS *` | – | CORS-preflight voor de pair-routes |

Auth-middleware: `ParseAuth`, server ophalen (onbekend → 401), id in header == `{id}` in pad (anders 403), `VerifyRequest` met `cfg.Now()` (fout → 401). Body max 64 KB (413). Rate limits uit Global Constraints (429). Client-IP: `X-Forwarded-For` (laatste waarde) alleen als `RemoteAddr` binnen `Config.TrustedProxies` valt (standaard loopback), anders `RemoteAddr`. Test: `TestClientIPFromTrustedProxy` (verzoek van 127.0.0.1 met `X-Forwarded-For: 203.0.113.9` telt voor 203.0.113.9; van een niet-vertrouwd adres telt de header niet).

- [ ] **Step 1: Write the failing tests** — met `dns.NewMemory()`, `store.Open(":memory:")`, nepklok:
  - `TestRegisterAndSetAddress`: register → `SetAddress("192.168.2.6", 8443)` → memory-DNS heeft A `<id>.s.yomi.watch` = `192.168.2.6`.
  - `TestSetAddressRejectsPublicIP`: `8.8.8.8` → `*client.Error{Status:400}`, DNS onveranderd.
  - `TestSetAddressDNSFailure`: provider die altijd faalt → 502; daarna `GetServer` heeft nog geen LANIP.
  - `TestSignatureFromOtherServer`: client A tekent request voor pad van server B → 403; verkeerde sleutel → 401; klok +301 s → 401.
  - `TestPairingFlow`: tv `POST /v1/pair` (gewone `http.Post`) → server `ClaimPairing("k7p 4qx"-stijl van de echte code, kleine letters met spatie)` → tv `GET /v1/pair/{token}` → 200 met `https://<id>.s.yomi.watch:8443`.
  - `TestClaimWithoutAddress` → 409; `TestClaimTwice` → 409; `TestClaimExpired` (klok +11 min) → 410; `TestPollUnknown` → 404.
  - `TestPairCORS`: `OPTIONS /v1/pair` met `Origin: https://flowan.github.io` → `Access-Control-Allow-Origin` aanwezig.
  - `TestRegisterRateLimit`: 6e registratie vanaf hetzelfde IP binnen het uur → 429.
  - `TestACMEChallenge`: set → TXT aanwezig; clear → weg.
  - `TestConfigReturnsTMDBKey`.
- [ ] **Step 2: Run** `go test ./...` — Expected: FAIL.
- [ ] **Step 3: Implement** `internal/api` en `client`.
- [ ] **Step 4: Run** `go test ./...` — Expected: PASS.
- [ ] **Step 5: Commit** `git add -A && git commit -m "api en client"`

### Task 8: Programma, Docker en documentatie

**Files:** Create `cmd/yomi-connect/main.go`, `Dockerfile`, `deploy/Caddyfile`, `deploy/compose.yaml`, Modify `README.md`

Configuratie via omgevingsvariabelen: `YOMI_CONNECT_ADDR` (standaard `:8080`), `YOMI_CONNECT_DB` (standaard `yomi-connect.db`), `YOMI_CONNECT_ZONE` (standaard `s.yomi.watch`), `YOMI_CONNECT_ORIGINS` (komma-gescheiden, standaard `*`), `YOMI_CONNECT_TRUSTED_PROXIES` (komma-gescheiden CIDR's, standaard `127.0.0.0/8,::1/128`), `YOMI_DNS` (`memory` | `cloudflare`, standaard `memory`), `CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_ZONE_ID`, `TMDB_KEY`. Ontbreekt bij `cloudflare` een token/zone-ID → stoppen met duidelijke melding. Logging met `log/slog` (JSON). Graceful shutdown op SIGTERM.

- [ ] **Step 1:** `main.go` en een multi-stage `Dockerfile` (`golang:1.23` → `gcr.io/distroless/static`, `CGO_ENABLED=0`).
- [ ] **Step 2: Verify** `go build ./... && YOMI_DNS=memory go run ./cmd/yomi-connect &` en `curl -s -X POST localhost:8080/v1/pair` — Expected: JSON met `code` (6 tekens) en `pollToken`.
- [ ] **Step 3: Verify** `docker build -t yomi-connect .` — Expected: build slaagt.
- [ ] **Step 4:** `deploy/Caddyfile` (`connect.yomi.watch { reverse_proxy yomi-connect:8080 }`, automatische Let's Encrypt) en `deploy/compose.yaml` (services `caddy` (image `caddy:2`, poorten 80/443, volumes voor data/config) en `yomi-connect` (eigen image, volume voor de database, `YOMI_CONNECT_TRUSTED_PROXIES` = het compose-netwerk)). Verify: `docker compose -f deploy/compose.yaml config` — Expected: geen fouten.
- [ ] **Step 5:** README: wat de dienst doet, configuratie, draaien lokaal/Docker, achter Caddy op `connect.yomi.watch` (zie `deploy/`), DNS-provider instellen, Public Suffix List-aanvraag voor `s.yomi.watch`.
- [ ] **Step 6: Commit** `git add -A && git commit -m "yomi-connect: programma, Docker, Caddy en README"`
