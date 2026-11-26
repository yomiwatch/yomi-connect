#!/usr/bin/env bash
# Install and activate a release of the Yomi TV app (the static yomi-tv
# build) on the VPS.
#
# Installed by setup-vps.sh (only with TV_APP_HOST) as
# /usr/local/sbin/yomi-tv-activate and run as root. The `deploy-tv` user can
# only run it without arguments (forced SSH command + sudoers); an admin can
# also use the options below.
#
# Deploy protocol (no arguments): stdin carries one header line
#
#     <version> <sha256> <signature>\n
#
# followed by the raw bytes of a gzipped tar of the dist directory
# (index.html at its top level). <signature> is the base64 (one line, no
# wrapping) of the armored SSH signature of that tar.gz, made with
# `ssh-keygen -Y sign -n yomi-tv-release` by a key listed in
# /etc/yomi-connect/tv-release-signers (allowed_signers format). The
# namespace differs from Connect's (yomi-connect-release), so a signature
# for one never validates the other. Example:
#
#     ssh-keygen -Y sign -f ~/.ssh/yomi-connect-release -n yomi-tv-release yomi-tv.tar.gz
#     { printf '%s %s %s\n' "$version" "$sha" "$(base64 <yomi-tv.tar.gz.sig | tr -d '\n')"
#       cat yomi-tv.tar.gz; } | ssh deploy-tv@host yomi-tv-activate
#
# Steps: validate the header, receive the archive, verify its checksum and
# its signature (refused when the signers file is missing, empty or writable
# by others). Only then is the archive looked into: regular files and
# directories only (no symlinks, hard links or devices), no absolute paths
# or `..`, at most 200 MB packed and unpacked, index.html at the top. It is
# unpacked into a temporary directory, installed as
# /var/www/yomi-tv/releases/<version>/ (root:root, files 0644, directories
# 0755), `current` is switched atomically, and https://<TV_APP_HOST>/ is
# fetched from Caddy on 127.0.0.1: when it does not serve the new index.html,
# `current` goes back to the previous release and the script exits non-zero.
# The 5 newest releases are kept, plus the one that was live before.
#
# Admin options (run as root):
#     yomi-tv-activate --list             list installed releases
#     yomi-tv-activate --switch <version> activate an installed release
#                                         (also releases installed by the old
#                                         deploy-tv.sh, with other names)
#
# Exit codes: 0 success, 1 activation failed (rolled back when possible),
# 2 invalid input or usage.
set -euo pipefail

# YOMI_TV_ACTIVATE_* overrides exist for the tests (deploy/test). sudo's
# env_reset drops them in production, so the deploy user cannot set them.
ROOT="${YOMI_TV_ACTIVATE_ROOT:-}"
APP_DIR="$ROOT/var/www/yomi-tv"
RELEASES="$APP_DIR/releases"
CURRENT="$APP_DIR/current"
# Root-only path (not the world-writable /run/lock).
LOCK_FILE="${YOMI_TV_ACTIVATE_LOCK:-$ROOT/run/yomi-tv-activate.lock}"
SIGNERS_FILE="$ROOT/etc/yomi-connect/tv-release-signers"
# TV_APP_HOST=<name>, written by setup-vps.sh.
CONFIG_FILE="$ROOT/etc/yomi-connect/tv-app.conf"
SIGNING_NAMESPACE="yomi-tv-release"
CHECK_TIMEOUT="${YOMI_TV_ACTIVATE_CHECK_TIMEOUT:-10}"
KEEP_RELEASES=5
MAX_BYTES=$((200 * 1024 * 1024))
MAX_ENTRIES=10000
MAX_HEADER=4096
# New releases: the same format as Connect's versions (the release tag).
VERSION_RE='^v?[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$'
# Installed releases may also have the names the old deploy-tv.sh gave them
# (e.g. 20261126T190400Z-5217a6f); --list and --switch accept those.
RELEASE_NAME_RE='^[0-9A-Za-z][0-9A-Za-z._+-]{0,79}$'
SHA_RE='^[0-9a-f]{64}$'
SIG_RE='^[A-Za-z0-9+/]+={0,2}$'
HOST_RE='^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$'
HEADER_FORMAT="'<version> <sha256> <base64 signature>'"

# The SSH client (CI) may disappear at any moment: once a release is
# switched, the check and the rollback must always complete. The journal
# (logger) keeps the record.
trap '' PIPE HUP

say() { printf '%s\n' "$*" 2>/dev/null || true; }
say_err() { printf '%s\n' "$*" >&2 2>/dev/null || true; }

log() {
	say "$*"
	logger -t yomi-tv-activate -- "$*" 2>/dev/null || true
}

fail() {
	local code=$1
	shift
	say_err "error: $*"
	logger -t yomi-tv-activate -p user.err -- "error: $*" 2>/dev/null || true
	exit "$code"
}

usage() {
	cat >&2 <<'EOF'
usage: yomi-tv-activate                     < header + tar.gz on stdin
       yomi-tv-activate --list
       yomi-tv-activate --switch <version>
The stdin form expects a first line "<version> <sha256> <base64 signature>"
followed by the gzipped tar of the dist (see the comment at the top of this script).
EOF
	exit 2
}

valid_version() { [[ $1 =~ $VERSION_RE ]] && [[ $1 != *..* ]]; }
valid_release_name() { [[ $1 =~ $RELEASE_NAME_RE ]] && [[ $1 != *..* ]]; }

# TV_APP_HOST from the config file (read, never sourced).
load_host() {
	[[ -f $CONFIG_FILE ]] || fail 2 "$CONFIG_FILE is missing: set TV_APP_HOST in vps.env and re-run setup-vps.sh"
	TV_APP_HOST=$(sed -n 's/^TV_APP_HOST=//p' "$CONFIG_FILE" | head -n 1)
	[[ $TV_APP_HOST =~ $HOST_RE ]] || fail 2 "$CONFIG_FILE has no valid TV_APP_HOST"
	[[ -d $RELEASES ]] || fail 2 "$RELEASES does not exist: re-run setup-vps.sh"
}

# Prints the release name `current` points to, or nothing.
current_release() {
	local target
	target=$(readlink "$CURRENT" 2>/dev/null) || return 0
	basename "$target"
}

switch_to() {
	ln -sfn "releases/$1" "$APP_DIR/.current.tmp"
	mv -fT "$APP_DIR/.current.tmp" "$CURRENT"
}

# Removes `current` (back to "no release": Caddy answers 404).
switch_to_none() { rm -f -- "$CURRENT"; }

# served_ok <version>: Caddy serves that release's index.html at
# https://TV_APP_HOST/. The request goes to 127.0.0.1 (--resolve), so this
# checks Caddy and the symlink, not DNS. -k: the connection never leaves the
# machine, and the check is about the content, not the certificate (a
# certificate needs DNS first and is renewed by Caddy on its own).
served_ok() {
	local version=$1 deadline tmp
	tmp=$(mktemp)
	deadline=$((SECONDS + CHECK_TIMEOUT))
	while :; do
		if curl -fsS -k --max-time 5 --resolve "$TV_APP_HOST:443:127.0.0.1" \
			-o "$tmp" "https://$TV_APP_HOST/" 2>/dev/null &&
			cmp -s "$tmp" "$RELEASES/$version/index.html"; then
			rm -f "$tmp"
			return 0
		fi
		((SECONDS < deadline)) || break
		sleep 1
	done
	rm -f "$tmp"
	return 1
}

# activate <version> <previous>: switches and checks; on failure switches
# back to <previous> (or to no release). Returns 0 on success, 1 on failure.
activate() {
	local version=$1 previous=$2
	log "activating $version (previous: ${previous:-none})"
	touch "$RELEASES/$version"
	switch_to "$version"
	if served_ok "$version"; then
		log "https://$TV_APP_HOST/ serves $version"
		return 0
	fi
	log "error: https://$TV_APP_HOST/ (on 127.0.0.1) does not serve the index.html of $version within ${CHECK_TIMEOUT}s; check: journalctl -u caddy"
	if [[ -n $previous && $previous != "$version" && -f $RELEASES/$previous/index.html ]]; then
		log "switching back to $previous"
		switch_to "$previous"
		if served_ok "$previous"; then
			log "switched back to $previous; it is served"
		else
			log "$previous is NOT served either; check: journalctl -u caddy"
		fi
	else
		log "no previous release: removing current (the site answers 404)"
		switch_to_none
	fi
	return 1
}

# Lists release directories, newest first (by modification time, which
# activate updates).
release_names() {
	local name
	[[ -d $RELEASES ]] || return 0
	# Names are checked against the pattern (no whitespace), so ls is safe.
	# shellcheck disable=SC2045
	for name in $(ls -1t "$RELEASES"); do
		[[ $name != .* && -d $RELEASES/$name && ! -L $RELEASES/$name ]] || continue
		valid_release_name "$name" || continue
		printf '%s\n' "$name"
	done
}

prune() {
	local keep_current keep_previous=$1 count=0 name
	keep_current=$(current_release)
	for name in $(release_names); do
		count=$((count + 1))
		if ((count > KEEP_RELEASES)) && [[ $name != "$keep_current" && $name != "$keep_previous" ]]; then
			log "removing old release $name"
			rm -rf -- "${RELEASES:?}/$name"
		fi
	done
}

take_lock() {
	local old_umask
	old_umask=$(umask)
	mkdir -p "$(dirname "$LOCK_FILE")"
	# 0600: only root can open, and so hold, the lock.
	umask 077
	exec 9>"$LOCK_FILE"
	umask "$old_umask"
	flock -n 9 || fail 1 "another TV app activation is running"
}

cmd_list() {
	local cur name n=0
	cur=$(current_release)
	for name in $(release_names); do
		n=$((n + 1))
		if [[ $name == "$cur" ]]; then
			printf '* %-48s %s\n' "$name" "$(date -r "$RELEASES/$name" '+%F %R')"
		else
			printf '  %-48s %s\n' "$name" "$(date -r "$RELEASES/$name" '+%F %R')"
		fi
	done
	((n)) || echo "no releases yet"
}

cmd_switch() {
	local version=$1 previous
	valid_release_name "$version" || fail 2 "invalid version '$version'"
	load_host
	[[ -d $RELEASES/$version && ! -L $RELEASES/$version && -f $RELEASES/$version/index.html ]] ||
		fail 2 "release $version is not installed (see --list)"
	take_lock
	previous=$(current_release)
	activate "$version" "$previous" || fail 1 "switch to $version failed"
}

# Refuses unless the signers file exists, is a regular file and only root
# can change it.
check_signers_file() {
	[[ -f $SIGNERS_FILE && -s $SIGNERS_FILE ]] ||
		fail 2 "no TV release signers configured ($SIGNERS_FILE is missing or empty): refusing to deploy. Set TV_RELEASE_SIGNING_PUBKEYS in vps.env and re-run setup-vps.sh"
	local owner mode
	read -r owner mode < <(stat -c '%u %a' "$SIGNERS_FILE")
	if [[ $(id -u) == 0 && $owner != 0 ]]; then
		fail 2 "$SIGNERS_FILE is not owned by root: refusing to deploy"
	fi
	((8#$mode & 8#022)) && fail 2 "$SIGNERS_FILE is writable by group or others: refusing to deploy"
	return 0
}

# verify_signature <file> <signature file>: prints the signer's principal.
verify_signature() {
	local file=$1 sig=$2 principals principal
	# find-principals only matches the key; verify checks the signature, the
	# namespace and the key's namespaces= restriction.
	principals=$(ssh-keygen -Y find-principals -f "$SIGNERS_FILE" -s "$sig" 2>/dev/null) || principals=""
	principal=$(printf '%s\n' "$principals" | head -n 1)
	[[ -n $principal ]] || return 1
	ssh-keygen -Y verify -f "$SIGNERS_FILE" -I "$principal" -n "$SIGNING_NAMESPACE" -s "$sig" <"$file" >/dev/null 2>&1 || return 1
	printf '%s\n' "$principal"
}

# check_archive <tar.gz>: fails unless every entry is a regular file or a
# directory with a relative path without `..`, and the whole thing stays
# within the size limits. Runs only on a verified archive.
check_archive() {
	local tgz=$1 names types entry unpacked count
	unpacked=$(gzip -dc <"$tgz" 2>/dev/null | head -c $((MAX_BYTES + 1)) | wc -c) || true
	((unpacked > 0)) || fail 2 "the archive is not gzip data"
	((unpacked <= MAX_BYTES)) || fail 2 "the archive unpacks to more than $MAX_BYTES bytes"
	# -P lists the names exactly as stored (no stripped leading /); GNU tar
	# escapes control characters and backslashes with a backslash.
	names=$(tar -tzPf "$tgz" 2>/dev/null) || fail 2 "not a gzipped tar archive"
	types=$(tar -tvzPf "$tgz" 2>/dev/null | cut -c1) || fail 2 "not a gzipped tar archive"
	[[ -n $names ]] || fail 2 "the archive is empty"
	count=$(wc -l <<<"$names")
	((count <= MAX_ENTRIES)) || fail 2 "the archive has more than $MAX_ENTRIES entries"
	[[ $count == "$(wc -l <<<"$types")" ]] || fail 2 "unexpected archive listing"
	while IFS= read -r entry; do
		case $entry in /*) fail 2 "absolute path in the archive: $entry" ;; esac
		case /$entry/ in */../*) fail 2 "'..' in the archive: $entry" ;; esac
		[[ $entry != *\\* && $entry != *[[:cntrl:]]* ]] || fail 2 "unexpected characters in an archive name: $entry"
	done <<<"$names"
	if grep -qv '^[-d]$' <<<"$types"; then
		fail 2 "the archive may only hold regular files and directories (no symlinks, hard links or devices)"
	fi
}

cmd_deploy() {
	local header version sha sig extra previous incoming size actual signer
	[[ -t 0 ]] && usage
	# -n: never read more than MAX_HEADER bytes looking for the newline.
	IFS= read -r -t 60 -n "$MAX_HEADER" header || fail 2 "no header line received (expected $HEADER_FORMAT)"
	((${#header} < MAX_HEADER)) || fail 2 "header line too long (expected $HEADER_FORMAT)"
	header=${header%$'\r'}
	read -r version sha sig extra <<<"$header" || true
	[[ -n ${version:-} && -n ${sha:-} && -z ${extra:-} ]] || fail 2 "malformed header (expected $HEADER_FORMAT)"
	[[ -n ${sig:-} ]] || fail 2 "the header has no signature (expected $HEADER_FORMAT); unsigned releases are refused"
	valid_version "$version" || fail 2 "invalid version '$version' (expected a version like v1.2.3)"
	[[ $sha =~ $SHA_RE ]] || fail 2 "invalid sha256 '$sha' (64 lowercase hex characters)"
	[[ $sig =~ $SIG_RE ]] || fail 2 "invalid signature (expected base64 of an armored SSH signature)"
	check_signers_file
	load_host

	take_lock
	[[ ! -e $RELEASES/$version ]] ||
		fail 2 "release $version is already installed; publish a new version, or switch with: sudo yomi-tv-activate --switch $version"
	incoming=$(mktemp -d "$RELEASES/.incoming.XXXXXX")
	# shellcheck disable=SC2064 # expand now: $incoming is local
	trap "rm -rf -- '$incoming'" EXIT
	chmod 0700 "$incoming"

	timeout 600 head -c $((MAX_BYTES + 1)) >"$incoming/release.tar.gz" || fail 2 "receiving the archive failed or timed out"
	size=$(stat -c %s "$incoming/release.tar.gz")
	((size > 0)) || fail 2 "no archive received after the header"
	((size <= MAX_BYTES)) || fail 2 "archive larger than $MAX_BYTES bytes"
	actual=$(sha256sum "$incoming/release.tar.gz" | cut -d' ' -f1)
	[[ $actual == "$sha" ]] || fail 2 "checksum mismatch: header says $sha, received $actual"
	printf '%s' "$sig" | base64 -d >"$incoming/release.sig" 2>/dev/null || fail 2 "invalid signature (not base64)"
	grep -q '^-----BEGIN SSH SIGNATURE-----' "$incoming/release.sig" || fail 2 "invalid signature (not an armored SSH signature)"
	signer=$(verify_signature "$incoming/release.tar.gz" "$incoming/release.sig") ||
		fail 2 "signature check failed: the archive is not signed by a key in $SIGNERS_FILE (namespace $SIGNING_NAMESPACE)"
	log "signature of $version verified (signer: $signer)"

	check_archive "$incoming/release.tar.gz"
	mkdir -m 0755 "$incoming/root"
	# --touch: the files get the install time, so the ETag Caddy derives from
	# mtime and size changes with every release (the archive's times are fixed).
	tar -xzf "$incoming/release.tar.gz" -C "$incoming/root" --no-same-owner --no-same-permissions \
		--touch --warning=no-unknown-keyword || fail 2 "unpacking the archive failed"
	[[ -z $(find "$incoming/root" ! -type f ! -type d) ]] || fail 2 "the archive holds something other than files and directories"
	[[ -f $incoming/root/index.html && ! -L $incoming/root/index.html ]] || fail 2 "the archive has no index.html at its top level"
	[[ $(id -u) != 0 ]] || chown -R 0:0 "$incoming/root"
	find "$incoming/root" -type d -exec chmod 0755 {} +
	find "$incoming/root" -type f -exec chmod 0644 {} +
	log "received $version ($size bytes, sha256 $sha)"

	mv -T "$incoming/root" "$RELEASES/$version"
	trap - EXIT
	rm -rf -- "$incoming"

	previous=$(current_release)
	if activate "$version" "$previous"; then
		prune "$previous"
		log "deployed $version"
		return 0
	fi
	[[ $(current_release) == "$version" ]] || rm -rf -- "${RELEASES:?}/$version"
	fail 1 "deploy of $version failed"
}

main() {
	case "${1:-}" in
	"") cmd_deploy ;;
	--list) [[ $# -eq 1 ]] || usage; cmd_list ;;
	--switch) [[ $# -eq 2 ]] || usage; cmd_switch "$2" ;;
	*) usage ;;
	esac
}

main "$@"
