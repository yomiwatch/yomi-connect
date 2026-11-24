#!/usr/bin/env bash
# Shared helpers for the deploy/test/*_test.sh scripts. Needs bash 4+ and GNU
# coreutils/util-linux (Linux); on macOS use deploy/test/run.sh (Docker).
set -euo pipefail

if ((BASH_VERSINFO[0] < 4)) || ! stat -c %s /dev/null >/dev/null 2>&1; then
	echo "these tests need bash 4+ and GNU tools (Linux); on macOS run deploy/test/run.sh" >&2
	exit 2
fi

TESTS_RUN=0
TESTS_FAILED=0
CURRENT_TEST=""

# shellcheck disable=SC2034 # used by the test scripts
DEPLOY_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

test_case() {
	CURRENT_TEST=$1
	TESTS_RUN=$((TESTS_RUN + 1))
	printf -- '- %s\n' "$1"
}

fail_test() {
	TESTS_FAILED=$((TESTS_FAILED + 1))
	printf '  FAIL [%s]: %s\n' "$CURRENT_TEST" "$*" >&2
}

assert_eq() {
	local expected=$1 actual=$2 what=${3:-value}
	[[ $expected == "$actual" ]] || fail_test "$what: expected '$expected', got '$actual'"
}

assert_contains() {
	local haystack=$1 needle=$2 what=${3:-output}
	[[ $haystack == *"$needle"* ]] || fail_test "$what does not contain '$needle'"$'\n'"--- $what:"$'\n'"$haystack"
}

assert_not_contains() {
	local haystack=$1 needle=$2 what=${3:-output}
	[[ $haystack != *"$needle"* ]] || fail_test "$what unexpectedly contains '$needle'"
}

assert_file_missing() { [[ ! -e $1 ]] || fail_test "$1 should not exist"; }
assert_file_exists() { [[ -e $1 ]] || fail_test "$1 should exist"; }

finish() {
	if ((TESTS_FAILED)); then
		printf '%d of %d test(s) FAILED\n' "$TESTS_FAILED" "$TESTS_RUN" >&2
		exit 1
	fi
	printf 'all %d tests passed\n' "$TESTS_RUN"
}
