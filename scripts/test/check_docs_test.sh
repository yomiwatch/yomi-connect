#!/usr/bin/env bash
# Tests for scripts/check-docs.sh, on throwaway repositories.
#
#     bash scripts/test/check_docs_test.sh       (macOS or Linux)
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
SCRIPT=$HERE/../check-docs.sh
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

TESTS_RUN=0
TESTS_FAILED=0
CURRENT_TEST=""
test_case() {
	CURRENT_TEST=$1
	TESTS_RUN=$((TESTS_RUN + 1))
	printf -- '- %s\n' "$1"
}
fail_test() {
	TESTS_FAILED=$((TESTS_FAILED + 1))
	printf '  FAIL [%s]: %s\n' "$CURRENT_TEST" "$*" >&2
}

# A repository with one tracked file $1 holding $2; extra files from the rest as name=content.
repo() {
	local dir=$WORK/r$TESTS_RUN
	rm -rf "$dir"
	mkdir -p "$dir/deploy" "$dir/docs"
	git -C "$dir" init -q
	printf '%s\n' "$2" >"$dir/$1"
	git -C "$dir" add "$1"
	echo "$dir"
}
passes() { (cd "$1" && bash "$SCRIPT" >/dev/null 2>&1) || fail_test "expected to pass"; }
fails() {
	local out
	if out=$(cd "$1" && bash "$SCRIPT" 2>&1); then
		fail_test "expected to fail"
	elif [[ -n ${2:-} && $out != *"$2"* ]]; then
		fail_test "output lacks '$2': $out"
	fi
}

test_case "loopback, private, documentation and CIDR addresses pass"
d=$(repo docs/a.md 'curl 127.0.0.1:8080, 10.0.0.0/8, 172.16.0.0/12, 192.168.1.5, 0.0.0.0, 100.64.0.0/10, 169.254.0.0/16, 203.0.113.10, 198.51.100.20, 192.0.2.1, 255.255.255.255, ::1, fc00::/7, fe80::1, 2001:db8::1, v1.2.3')
passes "$d"

test_case "a public IPv4 address in a document fails and names the file and line"
d=$(repo docs/a.md $'intro\nssh admin@46.225.188.65 uptime')
fails "$d" "docs/a.md:2"

test_case "a public IPv6 address in a document fails"
d=$(repo README.md 'Address: 2a01:4f8:1c19:77ae::1')
fails "$d" "README.md:1"

test_case "an untracked document is not checked"
d=$(repo docs/a.md 'fine')
printf '46.225.188.65\n' >"$d/docs/notes.md"
passes "$d"

test_case "the admin user and addresses from a local deploy/*.env are refused in a document"
d=$(repo docs/a.md 'ssh someadmin@connect.example uptime')
printf 'ADMIN_USER=someadmin\nVPS_IPV4=203.0.113.7\n' >"$d/deploy/vps.env"
fails "$d" "docs/a.md:1"

test_case "a local env file that is not set does not fail the check"
d=$(repo docs/a.md 'ssh <admin>@connect.example uptime')
printf 'ADMIN_USER=\n' >"$d/deploy/vps.env"
passes "$d"

printf '%d tests, %d failed\n' "$TESTS_RUN" "$TESTS_FAILED"
[[ $TESTS_FAILED -eq 0 ]]
