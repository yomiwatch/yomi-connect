# yomi-connect

Yomi Connect: de koppeldienst van Yomi (Go). Koppelt tv en server met een code en geeft elke server een eigen adres `<id>.s.yomi.watch` met een geldig certificaat. **Er gaat nooit video door deze dienst**: de dienst beheert alleen koppelcodes, DNS-records (A-records naar privé-IPv4-adressen) en ACME DNS-01-uitdagingen.

- Ontwerp (centraal document): [yomi-server/docs/superpowers/specs/2026-11-21-yomi-design.md](https://github.com/flowan/yomi-server/blob/main/docs/superpowers/specs/2026-11-21-yomi-design.md)
- Server: [yomi-server](https://github.com/flowan/yomi-server)
- Tv-app: [yomi-app](https://github.com/flowan/yomi-app)

## Routes

| Route | Wie | Doel |
|---|---|---|
| `POST /v1/servers` | server | Registreren (publieke sleutel); geeft `id` en hostnaam |
| `PUT /v1/servers/{id}/address` | server (ondertekend) | LAN-IP en poort, of eigen `https://`-adres, instellen |
| `PUT /v1/servers/{id}/acme-challenge` | server (ondertekend) | DNS-01-uitdaging zetten |
| `DELETE /v1/servers/{id}/acme-challenge` | server (ondertekend) | DNS-01-uitdaging opruimen |
| `POST /v1/pair` | tv (CORS) | Koppelcode aanvragen (6 tekens, 10 minuten geldig) |
| `GET /v1/pair/{token}` | tv (CORS) | Pollen tot de code geclaimd is; geeft het serveradres |
| `POST /v1/pair/claim` | server (ondertekend) | Koppelcode claimen (eenmalig) |
| `GET /v1/config` | server (ondertekend) | Configuratie, o.a. TMDB-sleutel |

Ondertekende verzoeken gebruiken Ed25519 (`Authorization: Yomi-Sig id=...,ts=...,sig=...`, klokverschil maximaal 300 s). Fouten komen als `{"fout": "..."}`.

### Statuscodes

`POST /v1/pair` (koppelcode aanvragen):

| Status | Betekenis |
|---|---|
| 201 | Code, `pollToken` en vervaltijd |
| 429 | Te veel aanvragen vanaf dit IP (30 per uur) |
| 503 | Te veel openstaande koppelcodes (maximaal 10.000 tegelijk); later opnieuw proberen |

`GET /v1/pair/{token}` (pollen door de tv):

| Status | Betekenis |
|---|---|
| 202 | Nog niet geclaimd (`{}`) |
| 200 | Geclaimd; `{"serverURL": ...}` met het adres van de server op het moment van claimen. Na de eerste geslaagde poll blijft dit ongeveer een minuut opvraagbaar, daarna 404 |
| 410 | Code verlopen (10 minuten) zonder claim |
| 404 | Onbekend token (of al opgehaald en voorbij die minuut) |
| 429 | Te veel polls vanaf dit IP (120 per minuut) |

`POST /v1/pair/claim` (claimen door de server):

| Status | Betekenis |
|---|---|
| 204 | Gekoppeld |
| 404 | Onbekende of ongeldige code |
| 409 | Code is al gebruikt |
| 410 | Code verlopen |
| 412 | De server heeft nog geen adres; eerst `PUT /v1/servers/{id}/address` |
| 429 | Te veel pogingen (zie limieten) |

### Limieten

- Registreren: 5 per uur per IP.
- Claimen: 10 per minuut per server én per IP (IPv6 per /64). Mislukte claims (onbekende of ongeldige code): 20 per uur per server én 20 per uur per IP (IPv6 per /48); daarna 429 tot het uur om is. Over alle servers samen maximaal 3000 mislukte claims per uur; daarboven weigert de dienst alle claims (429) tot het venster om is.
- Adres wijzigen (`PUT /v1/servers/{id}/address`): 20 per uur per server (429). Blijft het LAN-IP gelijk, dan wordt DNS niet aangeroepen (een nieuwe poort wordt wel opgeslagen).
- ACME (`PUT`/`DELETE /v1/servers/{id}/acme-challenge`): 20 per uur per server. Maximaal 4 verschillende TXT-waarden tegelijk op `_acme-challenge.<id>.<zone>`; een vijfde geeft 409 (ruim eerst oude waarden op). Dezelfde waarde opnieuw zetten maakt geen tweede record aan.

## Configuratie

Alles via omgevingsvariabelen.

| Variabele | Standaard | Betekenis |
|---|---|---|
| `YOMI_CONNECT_ADDR` | `:8080` | Luisteradres |
| `YOMI_CONNECT_DB` | `yomi-connect.db` | Pad naar de SQLite-database (in Docker `/data/yomi-connect.db`) |
| `YOMI_CONNECT_ZONE` | `s.yomi.watch` | DNS-zone waaronder serveradressen komen |
| `YOMI_CONNECT_ORIGINS` | `*` | CORS-herkomsten voor de tv-eindpunten, komma-gescheiden |
| `YOMI_CONNECT_TRUSTED_PROXIES` | `127.0.0.0/8,::1/128` | CIDR's van proxies waarvan `X-Forwarded-For` geloofd wordt |
| `YOMI_DNS` | `memory` | `memory` (alleen ontwikkeling) of `cloudflare` |
| `CLOUDFLARE_API_TOKEN` | | Verplicht bij `cloudflare` |
| `CLOUDFLARE_ZONE_ID` | | Verplicht bij `cloudflare` |
| `TMDB_KEY` | | TMDB-sleutel die servers via `/v1/config` ophalen |

Ontbreekt bij `cloudflare` een token of zone-ID, dan stopt de dienst met een duidelijke melding.

## Lokaal draaien

```sh
go test ./...
YOMI_DNS=memory go run ./cmd/yomi-connect
curl -s -X POST localhost:8080/v1/pair
```

Met `YOMI_DNS=memory` worden DNS-records alleen in het geheugen bewaard.

## Docker en Caddy

In `deploy/` staat een `compose.yaml` met Caddy (automatisch Let's Encrypt-certificaat voor `connect.yomi.watch`) voor de dienst.

```sh
cd deploy
export CLOUDFLARE_API_TOKEN=... CLOUDFLARE_ZONE_ID=... TMDB_KEY=...
docker compose up -d --build
```

Het compose-netwerk heeft een vast subnet (`172.30.0.0/24`); dat staat in `YOMI_CONNECT_TRUSTED_PROXIES`, zodat het echte client-IP uit `X-Forwarded-For` van Caddy gebruikt wordt voor rate limits. De database staat in het volume `data`. Let op: als de host poort 443 via IPv6 of Docker's userland proxy bereikbaar maakt, ziet Caddy mogelijk een gateway-IP in plaats van het client-IP (dat raakt de limieten per IP); publiceer de poorten zo dat het echte client-IP Caddy bereikt. Zorg dat `connect.yomi.watch` naar de host wijst en poort 80/443 open staan.

## DNS-provider instellen

Cloudflare: maak een API-token met de rechten Zone, DNS, Edit voor de zone van `s.yomi.watch` en zet `CLOUDFLARE_API_TOKEN`; het zone-ID staat op het overzicht van de zone (`CLOUDFLARE_ZONE_ID`). Zet `YOMI_DNS=cloudflare`.

Een andere provider toevoegen: implementeer `dns.Provider` in een nieuw bestand in `internal/dns` en voeg de naam toe aan `loadConfig` en `run` in `cmd/yomi-connect`.

## Public Suffix List

Omdat alle servers onder `s.yomi.watch` zitten, vraag je aan om `s.yomi.watch` in de [Public Suffix List](https://publicsuffix.org/submit/) op te nemen (pull request op `public_suffix_list.dat` in de private section, met een `_psl.s.yomi.watch` TXT-record als bewijs). Dan delen servers geen cookies en tellen certificaatlimieten per server.

## Clientpakket

`github.com/flowan/yomi-connect/client` is het Go-pakket dat `yomi-server` gebruikt: `client.New(baseURL, privateKey, id)` met `Register`, `SetAddress`, `SetCustomURL`, `SetChallenge`, `ClearChallenge`, `ClaimPairing` en `Config`. De gedeelde types en ondertekening staan in `protocol`.
