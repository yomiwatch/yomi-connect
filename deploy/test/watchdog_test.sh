#!/usr/bin/env bash
# Tests for deploy/watchdog.sh with fake systemctl, curl and dig.
# shellcheck source=deploy/test/lib.sh
source "$(dirname "$0")/lib.sh"

WATCHDOG="$DEPLOY_DIR/watchdog.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
FAKEBIN="$WORK/fakebin"
mkdir -p "$FAKEBIN"

# Behaviour is controlled by files in $FAKE_STATE: <unit>.state (is-active
# output); curl.fail and dig.fail make those checks fail.
cat >"$FAKEBIN/systemctl" <<'FAKE'
#!/usr/bin/env bash
if [[ $1 == is-active ]]; then
	cat "$FAKE_STATE/$2.state" 2>/dev/null || echo inactive
	exit 0
fi
echo "systemctl $*" >>"$FAKE_STATE/calls"
FAKE
cat >"$FAKEBIN/curl" <<'FAKE'
#!/usr/bin/env bash
[[ ! -e $FAKE_STATE/curl.fail ]]
FAKE
cat >"$FAKEBIN/dig" <<'FAKE'
#!/usr/bin/env bash
[[ -e $FAKE_STATE/dig.fail ]] || echo "ns1.yomi.watch. hostmaster.yomi.watch. 2026112401 10800 3600 604800 60"
FAKE
chmod +x "$FAKEBIN"/*

run_watchdog() {
	RC=0
	OUT=$(PATH="$FAKEBIN:$PATH" FAKE_STATE="$WORK" RUNTIME_DIRECTORY="$WORK/state" \
		YOMI_ACTIVATE_LOCK="$WORK/activate.lock" bash "$WATCHDOG" 2>&1) || RC=$?
}
calls() { cat "$WORK/calls" 2>/dev/null || true; }

echo active >"$WORK/yomi-connect.service.state"
echo active >"$WORK/pdns.service.state"

test_case "healthy services are left alone"
run_watchdog
assert_eq 0 "$RC" "exit code"
assert_eq "" "$(calls)" "systemctl calls"

test_case "yomi-connect is restarted after 3 consecutive failures"
touch "$WORK/curl.fail"
run_watchdog
assert_contains "$OUT" "yomi-connect: health check failed (1/3)"
run_watchdog
assert_eq "" "$(calls)" "no restart after 2 failures"
run_watchdog
assert_contains "$OUT" "restarting yomi-connect.service"
assert_eq "systemctl restart yomi-connect.service" "$(calls)" "systemctl calls"
assert_file_missing "$WORK/state/yomi-connect.failures"

test_case "a success resets the counter"
: >"$WORK/calls"
run_watchdog
run_watchdog
rm "$WORK/curl.fail"
run_watchdog
assert_contains "$OUT" "healthy again after 2 failed check(s)"
touch "$WORK/curl.fail"
run_watchdog
run_watchdog
assert_eq "" "$(calls)" "no restart"
rm -f "$WORK/curl.fail" "$WORK/state/yomi-connect.failures"

test_case "PowerDNS is restarted when it stops answering"
: >"$WORK/calls"
touch "$WORK/dig.fail"
run_watchdog
run_watchdog
run_watchdog
assert_eq "systemctl restart pdns.service" "$(calls)" "systemctl calls"
rm "$WORK/dig.fail"

test_case "a stopped service is not restarted"
: >"$WORK/calls"
echo inactive >"$WORK/yomi-connect.service.state"
touch "$WORK/curl.fail"
run_watchdog
run_watchdog
run_watchdog
assert_eq "" "$(calls)" "systemctl calls"

test_case "a failed service is restarted too"
echo failed >"$WORK/yomi-connect.service.state"
run_watchdog
run_watchdog
run_watchdog
assert_eq "systemctl restart yomi-connect.service" "$(calls)" "systemctl calls"
echo active >"$WORK/yomi-connect.service.state"

test_case "yomi-connect is not checked while a deploy holds the lock"
: >"$WORK/calls"
exec 8>"$WORK/activate.lock"
flock -n 8
run_watchdog
run_watchdog
run_watchdog
assert_eq "" "$(calls)" "systemctl calls"
exec 8>&-
rm -f "$WORK/curl.fail"

finish
