# Changelog

What changed in each release of Yomi Connect (connect.yomi.watch), for the people who run Yomi and
use it. New entries go under [Unreleased]; a release moves them under its version
(`docs/operations.md`, "Release notes").

## [Unreleased]

### Changes & Improvements

- **Calmer server list on the pairing page.** Under each remembered server its address stands on its own, and the server you used last gets a "Last used" label instead of a text after a dot.

### Security

- **Internet access checks can no longer be crowded out.** Connect now also limits the checks of a public address, custom URL or open port per internet address (20 per hour), so a single address with many registered servers can no longer use up the shared budget and delay the setup of internet access for everyone else.

## [0.4.0] - 2026-12-03

### Changes & Improvements

- **New Yomi logo.** The Connect pages (pairing a TV, going to your server) show the new Yomi logo
  and mark.

## [0.3.0] - 2026-12-02

### Changes & Improvements

- **Clear message when a Yomi server is too old.** A Yomi server below the oldest version Connect
  still supports now gets a "server too old" answer, so it can tell you to update instead of
  failing with an unclear error. Support for older servers only ends at least 12 months after
  their last release, and is announced at least 3 months ahead.
- **Open source.** Yomi Connect is now licensed under the AGPL-3.0. The part a Yomi server uses to
  talk to Connect is published separately (MPL-2.0), so yomi-server can be built from public
  sources.

## [0.2.0] - 2026-12-01

The first release of Yomi Connect at `connect.yomi.watch`: it pairs a TV with your Yomi server
and gives the server its own address with a valid certificate. No video ever passes through it.

### New Features

- **Pair a TV with a short code.** The TV shows a code and a QR code; scanning it opens a page
  where you pick your server, sign in there and confirm. Codes can be bound to the TV that asked
  for them, so a code read off someone else's screen is useless.
- **An address with a certificate for every server.** Each server gets `<id>.yomi.direct` (and
  `lan.<id>.yomi.direct` for your home network), with the DNS records it needs for a valid
  certificate.
- **Internet access.** With internet access on, `<id>.yomi.direct` points to your public address,
  but only after Connect has checked that your Yomi server really answers there; otherwise it
  stays on your home network address. A server without a home network (on a VPS) gets its public
  address only.
- **Your own address.** A server can use its own `https://` URL instead; Connect checks that it is
  really your Yomi server before it links to it.
- **Go to your server.** `connect.yomi.watch/go`, linked from yomi.watch, sends you to your
  server and remembers the servers you used in this browser. A server you have not used before is
  only added after you confirm it.
- **Privacy and abuse.** No accounts and nothing about viewers is stored. Abuse of a
  `yomi.direct` name can be reported to abuse@yomi.watch and the server blocked at once. Servers
  inactive for 90 days have their DNS records removed until they come back, keeping their name.
