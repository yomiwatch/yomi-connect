# yomi-connect

Yomi Connect is the pairing service of Yomi, running at `https://connect.yomi.watch`. It pairs a TV with a Yomi server using a short code and gives every server its own address `<id>.yomi.direct` with a valid certificate.

**No video ever passes through this service.** It only manages pairing codes, the DNS records of the servers and their ACME DNS-01 challenges. Per server there are two names: `lan.<id>.yomi.direct` points to the server's private IPv4 address, and `<id>.yomi.direct` to its public IPv4 address while internet access is on and verified, otherwise to the same private address. The public address is the source address of the server's own signed update, never a value the server names. It is only published after Yomi Connect has checked that this Yomi server answers there. Nothing is stored about viewers.

Abuse of a name under `yomi.direct` (phishing, malware): report it to **abuse@yomi.watch**. A server can be blocked at once.

`yomi.direct` is meant for the [Public Suffix List](https://publicsuffix.org/): every name under it belongs to a different, independent owner.

## Documents

- [docs/api.md](docs/api.md): the API, its errors and limits, the pages and the Go client that yomi-server uses (in [yomi-connect-sdk-go](https://github.com/yomiwatch/yomi-connect-sdk-go)).
- [docs/operations.md](docs/operations.md): the live installation, deploys, backups, DNS and blocking servers.
- [docs/design.md](docs/design.md): why it is built this way.
- Related repositories: [yomi-server](https://github.com/yomiwatch/yomi-server), [yomi-tv](https://github.com/yomiwatch/yomi-tv)

## Development

```sh
go test ./...
node --test internal/web/static/*.test.mjs   # remembered-servers helpers of the pages
deploy/test/run.sh                           # deploy scripts (Docker on macOS)
YOMI_DNS=memory go run ./cmd/yomi-connect    # DNS records only in memory
curl -s -X POST localhost:8080/v1/pair
```

## License

Yomi Connect is licensed under the [GNU Affero General Public License v3.0](LICENSE)
(AGPL-3.0). If you run a modified version of the service for others over a network, you must
offer them its source code. The protocol and the Go client that servers use are in
[yomi-connect-sdk-go](https://github.com/yomiwatch/yomi-connect-sdk-go) (MPL-2.0).
