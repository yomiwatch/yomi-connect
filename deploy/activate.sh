#!/usr/bin/env bash
# Install and activate a yomi-connect release on the VPS.
#
# Installed by setup-vps.sh as /usr/local/sbin/yomi-connect-activate and run
# as root. The `deploy` user can only run it without arguments (forced SSH
# command + sudoers); an admin can also use the options below.
#
# Deploy protocol (no arguments): stdin carries one header line
#
#     <version> <sha256>\n
#
# followed by the raw bytes of the linux binary. Example from a client:
#
#     { printf '%s %s\n' "$version" "$sha"; cat yomi-connect; } \
#       | ssh deploy@host yomi-connect-activate
#
# Steps: validate the header, receive and verify the binary, check that
# `yomi-connect -version` reports the same version, install it into
# /opt/yomi-connect/releases/<version>/, switch the `current` symlink,
# restart the service, wait for /healthz to report the new version and roll
# back to the previous release if it does not. The last 5 releases are kept.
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
LOCK_FILE="${YOMI_ACTIVATE_LOCK:-$ROOT/run/lock/yomi-connect-activate.lock}"
SERVICE="yomi-connect.service"
SERVICE_USER="yomi-connect"
HEALTH_URL="http://127.0.0.1:8080/healthz"
HEALTH_TIMEOUT="${YOMI_ACTIVATE_HEALTH_TIMEOUT:-30}"
KEEP_RELEASES=5
MAX_BYTES=$((200 * 1024 * 1024))
MAX_HEADER=200
VERSION_RE='^v?[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$'
SHA_RE='^[0-9a-f]{64}$'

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
The stdin form expects a first line "<version> <sha256>" followed by the binary.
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
	mkdir -p "$(dirname "$LOCK_FILE")"
	exec 9>"$LOCK_FILE"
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

cmd_deploy() {
	local header version sha extra previous incoming size actual reported fresh=0
	[[ -t 0 ]] && usage
	# -n: never read more than MAX_HEADER bytes looking for the newline.
	IFS= read -r -t 60 -n "$MAX_HEADER" header || fail 2 "no header line received (expected '<version> <sha256>')"
	((${#header} < MAX_HEADER)) || fail 2 "header line too long (expected '<version> <sha256>')"
	header=${header%$'\r'}
	read -r version sha extra <<<"$header" || true
	[[ -n ${version:-} && -n ${sha:-} && -z ${extra:-} ]] || fail 2 "malformed header (expected '<version> <sha256>')"
	valid_version "$version" || fail 2 "invalid version '$version'"
	[[ $sha =~ $SHA_RE ]] || fail 2 "invalid sha256 '$sha' (64 lowercase hex characters)"

	take_lock
	mkdir -p "$RELEASES"
	incoming=$(mktemp -d "$RELEASES/.incoming.XXXXXX")
	# shellcheck disable=SC2064 # expand now: $incoming is local
	trap "rm -rf -- '$incoming'" EXIT

	timeout 600 head -c $((MAX_BYTES + 1)) >"$incoming/yomi-connect" || fail 2 "receiving the binary failed or timed out"
	size=$(stat -c %s "$incoming/yomi-connect")
	((size > 0)) || fail 2 "no binary received after the header"
	((size <= MAX_BYTES)) || fail 2 "binary larger than $MAX_BYTES bytes"
	actual=$(sha256sum "$incoming/yomi-connect" | cut -d' ' -f1)
	[[ $actual == "$sha" ]] || fail 2 "checksum mismatch: header says $sha, received $actual"
	chmod 0755 "$incoming/yomi-connect"

	if [[ $(id -u) == 0 ]] && id "$SERVICE_USER" >/dev/null 2>&1; then
		chmod 0755 "$incoming"
		reported=$(timeout 10 runuser -u "$SERVICE_USER" -- "$incoming/yomi-connect" -version 2>&1) || reported=""
	else
		reported=$(timeout 10 "$incoming/yomi-connect" -version 2>&1) || reported=""
	fi
	reported=$(printf '%s\n' "$reported" | head -n 1)
	[[ " $reported " == *" $version "* ]] || fail 2 "binary reports version '$reported', expected '$version' (built with -ldflags \"-X main.version=$version\"?)"
	log "received $version ($size bytes, sha256 $sha)"

	if [[ -e $RELEASES/$version ]]; then
		local existing
		existing=$(sha256sum "$RELEASES/$version/yomi-connect" 2>/dev/null | cut -d' ' -f1 || true)
		[[ $existing == "$sha" ]] || fail 2 "release $version is already installed with a different binary (sha256 ${existing:-unknown}); publish a new version, or switch with: sudo yomi-connect-activate --switch $version"
		log "$version is already installed with the same binary; re-activating it"
	else
		chmod 0755 "$incoming"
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
