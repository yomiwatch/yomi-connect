#!/usr/bin/env bash
# Tests for deploy/activate.sh against a temporary root with fake systemctl,
# curl, journalctl and logger. The fake "service" runs whatever binary
# `current` points to; a binary containing the word BROKEN never gets healthy.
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
chmod +x "$FAKEBIN"/*

# make_binary <file> <reported version> [BROKEN]
make_binary() {
	# shellcheck disable=SC2016 # $1 belongs to the fake binary
	printf '#!/bin/sh\n# %s\nif [ "$1" = -version ]; then echo "yomi-connect %s"; exit 0; fi\nsleep 3600\n' \
		"${3:-ok}" "$2" >"$1"
	chmod +x "$1"
}

new_root() {
	ROOT="$WORK/root.$RANDOM$RANDOM"
	mkdir -p "$ROOT/opt/yomi-connect/releases" "$ROOT/run/lock"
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

# deploy <version> [reported version] [BROKEN]
deploy() {
	local v=$1 reported=${2:-$1} bin="$WORK/bin.$RANDOM"
	make_binary "$bin" "$reported" "${3:-ok}"
	run_activate "$v $(sha256sum "$bin" | cut -d' ' -f1)" "$bin"
}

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
run_activate "v1.2.0 $(printf '0%.0s' {1..64})" "$bin"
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
for header in "not-a-version $(printf 'a%.0s' {1..64})" "v1.2.0" "v1.2.0 abc" "v1.2.0 $(printf 'a%.0s' {1..64}) extra" "../../etc $(printf 'a%.0s' {1..64})" "v1.2.0/x $(printf 'a%.0s' {1..64})"; do
	run_activate "$header" "$bin"
	assert_eq 2 "$RC" "exit code for header '$header'"
done
assert_eq v1.1.0 "$(current)" "current"

test_case "empty binary is rejected"
: >"$WORK/empty"
run_activate "v1.2.0 $(sha256sum "$WORK/empty" | cut -d' ' -f1)" "$WORK/empty"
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
{ printf 'v1.1.0 %s\n' "$(sha256sum "$bin" | cut -d' ' -f1)"; cat "$bin"; } |
	{ PATH="$FAKEBIN:$PATH" YOMI_ACTIVATE_ROOT="$ROOT" YOMI_ACTIVATE_HEALTH_TIMEOUT=2 \
		bash "$ACTIVATE" 2>&1 || true; } | head -c 1 >/dev/null
assert_eq v1.0.0 "$(current)" "current after the dropped connection"
assert_eq v1.0.0 "$(cat "$ROOT/running")" "running version"
assert_eq 2 "$(grep -c 'restart yomi-connect.service' "$ROOT/calls")" "restarts (new + rollback)"
assert_file_missing "$ROOT/opt/yomi-connect/releases/v1.1.0"

test_case "an overlong header line is rejected"
new_root
run_activate "v1.0.0 $(printf 'a%.0s' {1..300})" "$WORK/empty"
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
sum=$(sha256sum "$bin" | cut -d' ' -f1)
run_activate "v2.0.0 $sum" "$bin"
assert_eq 0 "$RC" "first exit code"
run_activate "v2.0.0 $sum" "$bin"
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
exec 8>"$ROOT/run/lock/yomi-connect-activate.lock"
flock -n 8
deploy v3.1.0
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "another activation is running"
exec 8>&-

finish
