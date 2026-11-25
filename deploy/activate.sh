#!/usr/bin/env bash
# Install and activate a yomi-connect release on the VPS.
#
# Installed by setup-vps.sh as /usr/local/sbin/yomi-connect-activate and run
# as root. The `deploy` user can only run it without arguments (forced SSH
# command + sudoers); an admin can also use the options below.
#
# Deploy protocol (no arguments): stdin carries one header line
#
#     <version> <sha256> <signature>\n
#
# followed by the raw bytes of the linux binary. <signature> is the base64
# (one line, no wrapping) of the armored SSH signature of the binary, made
# with `ssh-keygen -Y sign -n yomi-connect-release` by a key listed in
# /etc/yomi-connect/release-signers (allowed_signers format). Example:
#
#     ssh-keygen -Y sign -f ~/.ssh/yomi-connect-release -n yomi-connect-release yomi-connect
#     { printf '%s %s %s\n' "$version" "$sha" "$(base64 <yomi-connect.sig | tr -d '\n')"
#       cat yomi-connect; } | ssh deploy@host yomi-connect-activate
#
# Steps: validate the header, receive the binary, verify its checksum and
# its signature (refused when the signers file is missing), check in a
# sandbox (transient systemd unit: dynamic user, no network, read-only
# system, 10 s) that `yomi-connect -version` reports the same version,
# install it into /opt/yomi-connect/releases/<version>/, switch the
# `current` symlink, restart the service, wait for /healthz to report the new
# version and roll back to the previous release if it does not. The last 5
# releases are kept. The binary is never made executable or run before its
# signature is verified.
#
# Admin options (run as root):
#     yomi-connect-activate --list             list installed releases
#     yomi-connect-activate --switch <version> activate an installed release
#
# Exit codes: 0 success, 1 activation failed (rolled back when possible),
# 2 invalid input or usage.
set -euo pipefail

# YOMI_ACTIVATE_* overrides exist for the tests (deploy/test). sudo's
# env_reset drops them in production, so the deploy user cannot set them.
ROOT="${YOMI_ACTIVATE_ROOT:-}"
APP_DIR="$ROOT/opt/yomi-connect"
RELEASES="$APP_DIR/releases"
CURRENT="$APP_DIR/current"
# Root-only path (not the world-writable /run/lock), shared with the watchdog.
LOCK_FILE="${YOMI_ACTIVATE_LOCK:-$ROOT/run/yomi-connect-activate.lock}"
SIGNERS_FILE="$ROOT/etc/yomi-connect/release-signers"
SIGNING_NAMESPACE="yomi-connect-release"
SYSTEMD_DIR="$ROOT/run/systemd/system"
SERVICE="yomi-connect.service"
SERVICE_USER="yomi-connect"
HEALTH_URL="http://127.0.0.1:8080/healthz"
HEALTH_TIMEOUT="${YOMI_ACTIVATE_HEALTH_TIMEOUT:-30}"
KEEP_RELEASES=5
MAX_BYTES=$((200 * 1024 * 1024))
# Version + sha256 + the base64 of an armored SSH signature (ed25519: ~400
# characters, RSA 4096: ~1200).
MAX_HEADER=4096
VERSION_RE='^v?[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$'
SHA_RE='^[0-9a-f]{64}$'
SIG_RE='^[A-Za-z0-9+/]+={0,2}$'
HEADER_FORMAT="'<version> <sha256> <base64 signature>'"

# The SSH client (CI) may disappear at any moment. Ignore SIGPIPE/SIGHUP and
# never let a failed write to stdout/stderr stop the script: once a release
# is switched, the restart, health check and rollback must always complete.
# The journal (logger) keeps the record.
trap '' PIPE HUP

say() { printf '%s\n' "$*" 2>/dev/null || true; }
say_err() { printf '%s\n' "$*" >&2 2>/dev/null || true; }

log() {
	say "$*"
	logger -t yomi-connect-activate -- "$*" 2>/dev/null || true
}

fail() {
	local code=$1
	shift
	say_err "error: $*"
	logger -t yomi-connect-activate -p user.err -- "error: $*" 2>/dev/null || true
	exit "$code"
}

usage() {
	cat >&2 <<'EOF'
usage: yomi-connect-activate                     < header + binary on stdin
       yomi-connect-activate --list
       yomi-connect-activate --switch <version>
The stdin form expects a first line "<version> <sha256> <base64 signature>"
followed by the binary (see the comment at the top of this script).
EOF
	exit 2
}

valid_version() {
	[[ $1 =~ $VERSION_RE ]] && [[ $1 != *..* ]]
}

# Prints the release name `current` points to, or nothing.
current_release() {
	local target
	target=$(readlink "$CURRENT" 2>/dev/null) || return 0
	basename "$target"
}

switch_to() {
	local version=$1
	ln -sfn "releases/$version" "$APP_DIR/.current.tmp"
	mv -fT "$APP_DIR/.current.tmp" "$CURRENT"
}

# Waits until /healthz answers 200 with the expected version.
wait_healthy() {
	local version=$1 deadline body
	deadline=$((SECONDS + HEALTH_TIMEOUT))
	local escaped=${version//./\\.}
	while ((SECONDS < deadline)); do
		if body=$(curl -fsS --max-time 2 "$HEALTH_URL" 2>/dev/null) &&
			[[ $body =~ \"version\"[[:space:]]*:[[:space:]]*\"$escaped\" ]]; then
			return 0
		fi
		sleep 1
	done
	return 1
}

restart_and_check() {
	local version=$1
	if ! systemctl restart "$SERVICE"; then
		return 1
	fi
	wait_healthy "$version"
}

show_service_log() {
	journalctl -u "$SERVICE" -n 30 --no-pager -o cat 2>/dev/null | sed 's/^/  | /' >&2 2>/dev/null || true
}

# Activates $1. On failure rolls back to $2 (if set and different).
# Returns 0 on success, 1 on failure.
activate() {
	local version=$1 previous=$2
	log "activating $version (previous: ${previous:-none})"
	touch "$RELEASES/$version"
	switch_to "$version"
	if restart_and_check "$version"; then
		log "$version is healthy"
		return 0
	fi
	log "error: $version did not become healthy within ${HEALTH_TIMEOUT}s; service log:"
	show_service_log
	if [[ -n $previous && $previous != "$version" && -x $RELEASES/$previous/yomi-connect ]]; then
		log "rolling back to $previous"
		switch_to "$previous"
		if restart_and_check "$previous"; then
			log "rolled back to $previous; it is healthy"
		else
			log "rollback to $previous is NOT healthy either; check: journalctl -u $SERVICE"
		fi
	else
		log "no previous release to roll back to"
	fi
	return 1
}

prune() {
	local keep_current keep_previous=$1 count=0 name
	keep_current=$(current_release)
	# Release names are validated versions (no whitespace), so ls is safe here.
	# shellcheck disable=SC2045
	for name in $(ls -1t "$RELEASES"); do
		[[ -d $RELEASES/$name && $name != .* ]] || continue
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
	flock -n 9 || fail 1 "another activation is running"
}

cmd_list() {
	local cur name
	cur=$(current_release)
	[[ -d $RELEASES ]] || return 0
	# shellcheck disable=SC2045
	for name in $(ls -1t "$RELEASES"); do
		[[ $name == .* ]] && continue
		if [[ $name == "$cur" ]]; then
			printf '* %s\n' "$name"
		else
			printf '  %s\n' "$name"
		fi
	done
}

cmd_switch() {
	local version=$1 previous
	valid_version "$version" || fail 2 "invalid version '$version'"
	[[ -x $RELEASES/$version/yomi-connect ]] || fail 2 "release $version is not installed (see --list)"
	take_lock
	previous=$(current_release)
	activate "$version" "$previous" || fail 1 "switch to $version failed"
}

# Refuses unless the signers file exists, is a regular file and only root
# can change it.
check_signers_file() {
	[[ -f $SIGNERS_FILE && -s $SIGNERS_FILE ]] ||
		fail 2 "no release signers configured ($SIGNERS_FILE is missing or empty): refusing to deploy. Set RELEASE_SIGNING_PUBKEYS in vps.env and re-run setup-vps.sh"
	local owner mode
	read -r owner mode < <(stat -c '%u %a' "$SIGNERS_FILE")
	if [[ $(id -u) == 0 && $owner != 0 ]]; then
		fail 2 "$SIGNERS_FILE is not owned by root: refusing to deploy"
	fi
	((8#$mode & 8#022)) && fail 2 "$SIGNERS_FILE is writable by group or others: refusing to deploy"
	return 0
}

# verify_signature <binary> <signature file>: prints the signer's principal.
verify_signature() {
	local bin=$1 sig=$2 principals principal
	# find-principals only matches the key; verify checks the signature, the
	# namespace and the key's namespaces= restriction.
	principals=$(ssh-keygen -Y find-principals -f "$SIGNERS_FILE" -s "$sig" 2>/dev/null) || principals=""
	principal=$(printf '%s\n' "$principals" | head -n 1)
	[[ -n $principal ]] || return 1
	ssh-keygen -Y verify -f "$SIGNERS_FILE" -I "$principal" -n "$SIGNING_NAMESPACE" -s "$sig" <"$bin" >/dev/null 2>&1 || return 1
	printf '%s\n' "$principal"
}

# Runs `<binary> -version` and prints the first line of its output. With
# systemd, in a transient sandboxed unit: a dynamic user, no network, a
# read-only file system, and the whole cgroup is killed after 10 s. Without
# systemd (the script tests) as the service user, or directly.
probe_version() {
	local bin=$1 out
	if [[ -d $SYSTEMD_DIR ]] && command -v systemd-run >/dev/null 2>&1; then
		out=$(timeout 30 systemd-run --quiet --wait --pipe --collect \
			--unit="yomi-connect-probe-$$" \
			-p DynamicUser=yes -p ProtectSystem=strict -p ProtectHome=yes \
			-p PrivateNetwork=yes -p PrivateTmp=yes -p PrivateDevices=yes \
			-p NoNewPrivileges=yes -p CapabilityBoundingSet= \
			-p RestrictAddressFamilies=AF_UNIX -p RuntimeMaxSec=10 \
			-p MemoryMax=256M -p TasksMax=64 \
			-- "$bin" -version </dev/null 2>&1) || out=""
	elif [[ $(id -u) == 0 ]] && id "$SERVICE_USER" >/dev/null 2>&1; then
		out=$(timeout 10 runuser -u "$SERVICE_USER" -- "$bin" -version </dev/null 2>&1) || out=""
	else
		out=$(timeout 10 "$bin" -version </dev/null 2>&1) || out=""
	fi
	printf '%s\n' "$out" | head -n 1
}

cmd_deploy() {
	local header version sha sig extra previous incoming size actual reported signer fresh=0
	[[ -t 0 ]] && usage
	# -n: never read more than MAX_HEADER bytes looking for the newline.
	IFS= read -r -t 60 -n "$MAX_HEADER" header || fail 2 "no header line received (expected $HEADER_FORMAT)"
	((${#header} < MAX_HEADER)) || fail 2 "header line too long (expected $HEADER_FORMAT)"
	header=${header%$'\r'}
	read -r version sha sig extra <<<"$header" || true
	[[ -n ${version:-} && -n ${sha:-} && -z ${extra:-} ]] || fail 2 "malformed header (expected $HEADER_FORMAT)"
	[[ -n ${sig:-} ]] || fail 2 "the header has no signature (expected $HEADER_FORMAT); unsigned releases are refused"
	valid_version "$version" || fail 2 "invalid version '$version'"
	[[ $sha =~ $SHA_RE ]] || fail 2 "invalid sha256 '$sha' (64 lowercase hex characters)"
	[[ $sig =~ $SIG_RE ]] || fail 2 "invalid signature (expected base64 of an armored SSH signature)"
	check_signers_file

	take_lock
	mkdir -p "$RELEASES"
	incoming=$(mktemp -d "$RELEASES/.incoming.XXXXXX")
	# shellcheck disable=SC2064 # expand now: $incoming is local
	trap "rm -rf -- '$incoming'" EXIT

	# umask 077: the binary stays 0600 (not executable) until it is verified.
	(umask 077 && timeout 600 head -c $((MAX_BYTES + 1)) >"$incoming/yomi-connect") || fail 2 "receiving the binary failed or timed out"
	size=$(stat -c %s "$incoming/yomi-connect")
	((size > 0)) || fail 2 "no binary received after the header"
	((size <= MAX_BYTES)) || fail 2 "binary larger than $MAX_BYTES bytes"
	actual=$(sha256sum "$incoming/yomi-connect" | cut -d' ' -f1)
	[[ $actual == "$sha" ]] || fail 2 "checksum mismatch: header says $sha, received $actual"
	printf '%s' "$sig" | base64 -d >"$incoming/yomi-connect.sig" 2>/dev/null || fail 2 "invalid signature (not base64)"
	grep -q '^-----BEGIN SSH SIGNATURE-----' "$incoming/yomi-connect.sig" || fail 2 "invalid signature (not an armored SSH signature)"
	signer=$(verify_signature "$incoming/yomi-connect" "$incoming/yomi-connect.sig") ||
		fail 2 "signature check failed: the binary is not signed by a key in $SIGNERS_FILE (namespace $SIGNING_NAMESPACE)"
	log "signature of $version verified (signer: $signer)"

	chmod 0755 "$incoming" "$incoming/yomi-connect"
	chmod 0644 "$incoming/yomi-connect.sig"
	reported=$(probe_version "$incoming/yomi-connect")
	[[ " $reported " == *" $version "* ]] || fail 2 "binary reports version '$reported', expected '$version' (built with -ldflags \"-X main.version=$version\"?)"
	log "received $version ($size bytes, sha256 $sha)"

	if [[ -e $RELEASES/$version ]]; then
		local existing
		existing=$(sha256sum "$RELEASES/$version/yomi-connect" 2>/dev/null | cut -d' ' -f1 || true)
		[[ $existing == "$sha" ]] || fail 2 "release $version is already installed with a different binary (sha256 ${existing:-unknown}); publish a new version, or switch with: sudo yomi-connect-activate --switch $version"
		log "$version is already installed with the same binary; re-activating it"
	else
		mv -T "$incoming" "$RELEASES/$version"
		fresh=1
	fi
	trap - EXIT
	rm -rf -- "$incoming"

	previous=$(current_release)
	if activate "$version" "$previous"; then
		prune "$previous"
		log "deployed $version"
		return 0
	fi
	if ((fresh)) && [[ $(current_release) != "$version" ]]; then
		rm -rf -- "${RELEASES:?}/$version"
	fi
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
