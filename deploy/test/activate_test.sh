#!/usr/bin/env bash
# Tests for deploy/activate.sh against a temporary root with fake systemctl,
# curl, journalctl and logger. The fake "service" runs whatever binary
# `current` points to; a binary containing the word BROKEN never gets healthy.
# Releases are signed with a throwaway key (ssh-keygen -Y sign) listed in the
# root's etc/yomi-connect/release-signers. Every run of a fake binary is
# recorded in $ROOT/ran, so tests can check that a rejected binary never ran.
# shellcheck source=deploy/test/lib.sh
source "$(dirname "$0")/lib.sh"

ACTIVATE="$DEPLOY_DIR/activate.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

FAKEBIN="$WORK/fakebin"
mkdir -p "$FAKEBIN"

cat >"$FAKEBIN/systemctl" <<'EOF'
#!/usr/bin/env bash
echo "systemctl $*" >>"$YOMI_ACTIVATE_ROOT/calls"
if [[ $1 == restart ]]; then
	bin="$YOMI_ACTIVATE_ROOT/opt/yomi-connect/current/yomi-connect"
	if grep -q BROKEN "$bin"; then
		echo broken >"$YOMI_ACTIVATE_ROOT/running"
	else
		"$bin" -version | awk '{print $NF}' >"$YOMI_ACTIVATE_ROOT/running"
	fi
fi
EOF
cat >"$FAKEBIN/curl" <<'EOF'
#!/usr/bin/env bash
running=$(cat "$YOMI_ACTIVATE_ROOT/running" 2>/dev/null || true)
if [[ -z $running || $running == broken ]]; then
	echo "curl: (7) Failed to connect" >&2
	exit 7
fi
printf '{"status":"ok","version":"%s"}\n' "$running"
EOF
cat >"$FAKEBIN/journalctl" <<'EOF'
#!/usr/bin/env bash
echo "fake service log line"
EOF
cat >"$FAKEBIN/logger" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
# Records its arguments and runs the command after "--" (activate.sh only
# uses it when $ROOT/run/systemd/system exists).
cat >"$FAKEBIN/systemd-run" <<'EOF'
#!/usr/bin/env bash
echo "systemd-run $*" >>"$YOMI_ACTIVATE_ROOT/calls"
while (($#)) && [[ $1 != -- ]]; do shift; done
shift
exec "$@"
EOF
chmod +x "$FAKEBIN"/*

NAMESPACE=yomi-connect-release
ssh-keygen -q -t ed25519 -N '' -C release-ci -f "$WORK/signer"
ssh-keygen -q -t ed25519 -N '' -C release-owner -f "$WORK/signer2"
ssh-keygen -q -t ed25519 -N '' -C stranger -f "$WORK/stranger"

# signers_line <principal> <public key file>
signers_line() { printf '%s namespaces="%s" %s\n' "$1" "$NAMESPACE" "$(cut -d' ' -f1,2 "$2")"; }

# sign <binary> [key] [namespace]: prints the header's signature field.
sign() {
	local bin=$1 key=${2:-$WORK/signer} ns=${3:-$NAMESPACE}
	rm -f "$bin.sig"
	ssh-keygen -q -Y sign -f "$key" -n "$ns" "$bin" >/dev/null 2>&1 || { echo "signing failed" >&2; return 1; }
	base64 -w0 <"$bin.sig"
}

# make_binary <file> <reported version> [BROKEN]
make_binary() {
	# shellcheck disable=SC2016 # $1 belongs to the fake binary
	printf '#!/bin/sh\n# %s\necho "$*" >>"$YOMI_ACTIVATE_ROOT/ran"\nif [ "$1" = -version ]; then echo "yomi-connect %s"; exit 0; fi\nsleep 3600\n' \
		"${3:-ok}" "$2" >"$1"
	chmod +x "$1"
}

new_root() {
	ROOT="$WORK/root.$RANDOM$RANDOM"
	mkdir -p "$ROOT/opt/yomi-connect/releases" "$ROOT/run" "$ROOT/etc/yomi-connect"
	signers_line release-ci "$WORK/signer.pub" >"$ROOT/etc/yomi-connect/release-signers"
	signers_line release-owner "$WORK/signer2.pub" >>"$ROOT/etc/yomi-connect/release-signers"
	chmod 0644 "$ROOT/etc/yomi-connect/release-signers"
}

# run_activate <header> <binary file> [args...]; sets OUT and RC.
run_activate() {
	local header=$1 bin=$2
	shift 2
	RC=0
	OUT=$({ printf '%s\n' "$header"; cat "$bin"; } |
		PATH="$FAKEBIN:$PATH" YOMI_ACTIVATE_ROOT="$ROOT" YOMI_ACTIVATE_HEALTH_TIMEOUT=2 \
			bash "$ACTIVATE" "$@" 2>&1) || RC=$?
}

# header <version> <binary> [key] [namespace]: a signed header line.
header() { printf '%s %s %s' "$1" "$(sha256sum "$2" | cut -d' ' -f1)" "$(sign "$2" "${3:-}" "${4:-}")"; }

# deploy <version> [reported version] [BROKEN]
deploy() {
	local v=$1 reported=${2:-$1} bin="$WORK/bin.$RANDOM"
	make_binary "$bin" "$reported" "${3:-ok}"
	run_activate "$(header "$v" "$bin")" "$bin"
}

ran() { cat "$ROOT/ran" 2>/dev/null || true; }

current() { basename "$(readlink "$ROOT/opt/yomi-connect/current" 2>/dev/null)" 2>/dev/null || true; }

admin() {
	RC=0
	OUT=$(PATH="$FAKEBIN:$PATH" YOMI_ACTIVATE_ROOT="$ROOT" YOMI_ACTIVATE_HEALTH_TIMEOUT=2 \
		bash "$ACTIVATE" "$@" </dev/null 2>&1) || RC=$?
}

no_leftovers() {
	local left
	left=$(find "$ROOT/opt/yomi-connect/releases" -maxdepth 1 -name '.incoming.*')
	[[ -z $left ]] || fail_test "temporary directory left behind: $left"
}

test_case "first deploy installs, switches and restarts"
new_root
deploy v1.0.0
assert_eq 0 "$RC" "exit code"
assert_eq v1.0.0 "$(current)" "current"
assert_file_exists "$ROOT/opt/yomi-connect/releases/v1.0.0/yomi-connect"
assert_contains "$(cat "$ROOT/calls")" "systemctl restart yomi-connect.service" "systemctl calls"
assert_contains "$OUT" "deployed v1.0.0"
no_leftovers

test_case "second deploy switches to the new version"
deploy v1.1.0
assert_eq 0 "$RC" "exit code"
assert_eq v1.1.0 "$(current)" "current"
assert_file_exists "$ROOT/opt/yomi-connect/releases/v1.0.0"

test_case "bad checksum is rejected before anything changes"
bin="$WORK/bad-sum"
make_binary "$bin" v1.2.0
run_activate "v1.2.0 $(printf '0%.0s' {1..64}) $(sign "$bin")" "$bin"
assert_eq 2 "$RC" "exit code"
assert_contains "$OUT" "checksum mismatch"
assert_eq v1.1.0 "$(current)" "current"
assert_file_missing "$ROOT/opt/yomi-connect/releases/v1.2.0"
no_leftovers

test_case "binary reporting another version is rejected"
deploy v1.2.0 v9.9.9
assert_eq 2 "$RC" "exit code"
assert_contains "$OUT" "reports version"
assert_eq v1.1.0 "$(current)" "current"
assert_file_missing "$ROOT/opt/yomi-connect/releases/v1.2.0"

test_case "malformed headers are rejected"
sig=$(sign "$bin")
for h in "not-a-version $(printf 'a%.0s' {1..64}) $sig" "v1.2.0" "v1.2.0 abc $sig" "v1.2.0 $(printf 'a%.0s' {1..64}) $sig extra" \
	"../../etc $(printf 'a%.0s' {1..64}) $sig" "v1.2.0/x $(printf 'a%.0s' {1..64}) $sig" "v1.2.0 $(printf 'a%.0s' {1..64}) not*base64"; do
	run_activate "$h" "$bin"
	assert_eq 2 "$RC" "exit code for header '$h'"
done
assert_eq v1.1.0 "$(current)" "current"

test_case "empty binary is rejected"
: >"$WORK/empty"
run_activate "v1.2.0 $(sha256sum "$WORK/empty" | cut -d' ' -f1) $(sign "$WORK/empty")" "$WORK/empty"
assert_eq 2 "$RC" "exit code"
assert_contains "$OUT" "no binary received"

test_case "unhealthy release rolls back to the previous one"
: >"$ROOT/calls"
deploy v1.2.0 v1.2.0 BROKEN
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "did not become healthy"
assert_contains "$OUT" "rolled back to v1.1.0"
assert_contains "$OUT" "fake service log line" "service log in output"
assert_eq v1.1.0 "$(current)" "current"
assert_eq v1.1.0 "$(cat "$ROOT/running")" "running version"
assert_eq 2 "$(grep -c 'restart yomi-connect.service' "$ROOT/calls")" "restarts"
assert_file_missing "$ROOT/opt/yomi-connect/releases/v1.2.0"

test_case "rollback completes when the SSH client disappears mid-activation"
new_root
deploy v1.0.0
: >"$ROOT/calls"
bin="$WORK/broken-hup"
make_binary "$bin" v1.1.0 BROKEN
# The reader (head) exits after the first byte, so every later write by
# activate.sh hits a closed pipe, like a deploy whose SSH connection dropped.
RC=0
{ printf '%s\n' "$(header v1.1.0 "$bin")"; cat "$bin"; } |
	{ PATH="$FAKEBIN:$PATH" YOMI_ACTIVATE_ROOT="$ROOT" YOMI_ACTIVATE_HEALTH_TIMEOUT=2 \
		bash "$ACTIVATE" 2>&1 || true; } | head -c 1 >/dev/null
assert_eq v1.0.0 "$(current)" "current after the dropped connection"
assert_eq v1.0.0 "$(cat "$ROOT/running")" "running version"
assert_eq 2 "$(grep -c 'restart yomi-connect.service' "$ROOT/calls")" "restarts (new + rollback)"
assert_file_missing "$ROOT/opt/yomi-connect/releases/v1.1.0"

test_case "an overlong header line is rejected"
new_root
run_activate "v1.0.0 $(printf 'a%.0s' {1..64}) $(printf 'A%.0s' {1..5000})" "$WORK/empty"
assert_eq 2 "$RC" "exit code"
assert_contains "$OUT" "header line too long"

test_case "failed first deploy reports that there is nothing to roll back to"
new_root
deploy v1.0.0 v1.0.0 BROKEN
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "no previous release"

test_case "re-deploying the same version with the same binary is allowed"
new_root
bin="$WORK/same"
make_binary "$bin" v2.0.0
h=$(header v2.0.0 "$bin")
run_activate "$h" "$bin"
assert_eq 0 "$RC" "first exit code"
run_activate "$h" "$bin"
assert_eq 0 "$RC" "second exit code"
assert_contains "$OUT" "already installed with the same binary"

test_case "the same version with a different binary is refused"
deploy v2.0.0 v2.0.0 rebuilt
assert_eq 2 "$RC" "exit code"
assert_contains "$OUT" "different binary"
assert_eq v2.0.0 "$(current)" "current"

test_case "only the last 5 releases are kept"
new_root
for i in 1 2 3 4 5 6 7; do
	deploy "v3.0.$i"
	assert_eq 0 "$RC" "exit code v3.0.$i"
done
releases=$(find "$ROOT/opt/yomi-connect/releases" -mindepth 1 -maxdepth 1 -type d -printf '%f\n' | sort | tr '\n' ' ')
assert_eq "v3.0.3 v3.0.4 v3.0.5 v3.0.6 v3.0.7 " "$releases" "kept releases"
assert_eq v3.0.7 "$(current)" "current"

test_case "--list marks the current release"
admin --list
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "* v3.0.7"
assert_contains "$OUT" "  v3.0.3"

test_case "--switch activates an installed release"
admin --switch v3.0.5
assert_eq 0 "$RC" "exit code"
assert_eq v3.0.5 "$(current)" "current"
admin --switch v9.0.0
assert_eq 2 "$RC" "exit code for a missing release"
admin --bogus
assert_eq 2 "$RC" "exit code for an unknown option"

test_case "a running activation blocks a second one"
exec 8>"$ROOT/run/yomi-connect-activate.lock"
flock -n 8
deploy v3.1.0
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "another activation is running"
exec 8>&-

test_case "the lock file is root-only, outside /run/lock"
assert_eq 600 "$(stat -c %a "$ROOT/run/yomi-connect-activate.lock")" "lock file mode"

# rejected <what> <expected message>: checks that nothing was installed or run.
rejected() {
	assert_eq 2 "$RC" "exit code ($1)"
	assert_contains "$OUT" "$2"
	assert_eq "" "$(ran)" "runs of the rejected binary ($1)"
	assert_eq "" "$(current)" "current ($1)"
	assert_eq "" "$(find "$ROOT/opt/yomi-connect/releases" -mindepth 1 -maxdepth 1)" "releases ($1)"
}

test_case "an unsigned release (old two-field header) is refused"
new_root
bin="$WORK/unsigned"
make_binary "$bin" v4.0.0
run_activate "v4.0.0 $(sha256sum "$bin" | cut -d' ' -f1)" "$bin"
rejected unsigned "no signature"

test_case "a signature by an unknown key is refused before the binary runs"
new_root
run_activate "$(header v4.0.0 "$bin" "$WORK/stranger")" "$bin"
rejected "unknown key" "signature check failed"

test_case "a signature in another namespace is refused"
new_root
run_activate "$(header v4.0.0 "$bin" "$WORK/signer" file)" "$bin"
rejected "wrong namespace" "signature check failed"

test_case "a signature over another binary is refused"
new_root
other="$WORK/other"
make_binary "$other" v4.0.0 other
run_activate "v4.0.0 $(sha256sum "$bin" | cut -d' ' -f1) $(sign "$other")" "$bin"
rejected "signature of another file" "signature check failed"

test_case "a signature that is not an SSH signature is refused"
new_root
run_activate "v4.0.0 $(sha256sum "$bin" | cut -d' ' -f1) $(printf 'hello' | base64 -w0)" "$bin"
rejected "garbage signature" "not an armored SSH signature"

test_case "a missing signers file refuses every deploy"
new_root
rm "$ROOT/etc/yomi-connect/release-signers"
run_activate "$(header v4.0.0 "$bin")" "$bin"
rejected "no signers file" "no release signers configured"

test_case "a group-writable signers file is refused"
new_root
chmod 0664 "$ROOT/etc/yomi-connect/release-signers"
run_activate "$(header v4.0.0 "$bin")" "$bin"
rejected "writable signers file" "writable by group or others"

test_case "a second listed key (the owner's) is accepted, and the signer is logged"
new_root
run_activate "$(header v4.0.0 "$bin" "$WORK/signer2")" "$bin"
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "signer: release-owner"
assert_eq v4.0.0 "$(current)" "current"
assert_file_exists "$ROOT/opt/yomi-connect/releases/v4.0.0/yomi-connect.sig"

test_case "with systemd the version probe runs in a sandboxed transient unit"
new_root
mkdir -p "$ROOT/run/systemd/system"
deploy v4.1.0
assert_eq 0 "$RC" "exit code"
probe=$(grep '^systemd-run' "$ROOT/calls" || true)
for p in --wait --pipe --collect DynamicUser=yes ProtectSystem=strict PrivateNetwork=yes PrivateTmp=yes NoNewPrivileges=yes RuntimeMaxSec=10; do
	assert_contains "$probe" "$p" "systemd-run call"
done
assert_contains "$probe" "/.incoming." "probed binary path"
assert_contains "$probe" "yomi-connect -version" "probed command"

finish
