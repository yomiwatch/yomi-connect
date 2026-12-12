# yomi-connect

## SDK first

The Connect protocol is shared through `github.com/yomiwatch/yomi-connect-sdk-go` (repo
`../yomi-connect-sdk-go`), which yomi-server uses too. Before you build a new feature, check whether
part of it belongs in the SDK, and do that part there first:

- **In the SDK:** message types, the protocol and logic the server side needs as well. Add it there
  with its changelog entry, tag a new version, then move this service to that version.
- **Never a local copy** of a type or protocol detail that the SDK has or should have.
- **Here:** only what is this service's own.

## Changelog

`CHANGELOG.md` is the source of the release notes (`docs/operations.md`, "Release notes"). Keep it
current while working:

- **Every change a user can notice** gets an entry under `## [Unreleased]`, **in the same commit**
  as the change. Users are the people who run a Yomi server and use Connect for pairing, their
  `yomi.direct` address and certificate, and internet access, plus their viewers on the TV app.
  Not for tests, refactoring, CI, tooling, deploy scripts, VPS setup or internal docs.
- **Sections**, in this order, only when they have entries: `### New Features`,
  `### Changes & Improvements`, `### Bug Fixes`, `### Security`. With more than a few entries in a
  section, group them under `#### <topic>` (Pairing, Addresses & certificates, Internet access,
  Pages, TV app, …).
- **One entry** = `- **One-line summary.** One or two sentences for users: what changes and where
  they notice it (the pairing page, the server's address).` Bug fixes start with "Fixed". Write
  for the people who run Yomi, not for developers: no package names, no endpoints or schema
  details unless a server admin needs them.
- **Upgrading:** in bold inside the entry when a server admin must act (for example update
  yomi-server first).
- **One line per entry**, not hard-wrapped: a GitHub release description shows line breaks.
- **Update, don't stack:** a later change to something still under `[Unreleased]` edits that
  entry; a fix of something new in this release is not a separate bug fix.
- Never edit the section of a released version; the release workflow rolls `[Unreleased]`.

## No server addresses in the docs

This repository is public. Never put the IP address of a server (ours or a user's) or the admin
user's name in a tracked file: name a machine by its host name (`connect.yomi.watch`,
`ns1.yomi.watch`) and the user as `<admin>`; examples use the documentation ranges (`203.0.113.0/24`,
`198.51.100.0/24`, `2001:db8::/32`). The real values live only in `deploy/vps.env` and
`deploy/secondary.env` (ignored by git). `scripts/check-docs.sh` checks the documents (CI runs it;
on your Mac it also knows the values from those files): run it before you commit a doc change.

## User documentation

The user documentation lives in its own repo, `../docs` (shown on yomi.watch/docs). When a change
makes it wrong or incomplete, update it as part of the same work: a renamed button, menu item or
page, a setting that is added, moved or removed, a changed message in the log or the admin
screen, new or changed behavior a user can notice.

- **Names:** use the exact English labels the UI shows, and follow `../docs/readme.md`
  (structure, anchors, style).
- **Already released** (also text that is wrong today): commit on the oldest docs branch it
  applies to (now `0.x`), then merge that branch upwards into `main`.
- **Not released yet** (still under `[Unreleased]`): commit on `main` of the docs only; it goes
  live with the release.
- Not needed for internal changes (tests, refactoring, CI, tooling, developer docs).

## Separators in UI text

The middle dot "·" no longer glues texts together; the same rules hold in yomi-server (web app,
admin), yomi-tv and yomi-ios.

- **Season and episode code:** the only place for the dot: `S4 · E7`. What comes with it (time
  left, a title, "New") follows the rules below, never `S4 · E7 · …`.
- **Facts side by side** (an address and when it was used): separate parts with space, no glyph.
  The lead part in the normal text colour, the rest dimmed; a hidden ", " between parts for screen
  readers (`.sr-only` in `internal/web/static/yomi.css`).
- **Flags** ("Last used"): a label, `.badge`. New is filled in the accent colour, the others are
  outlined.
- **Notes are sentences** with normal punctuation: "Link created. It works once, until …".
- **No separators in translation strings:** each part is its own string; the layout joins them.
