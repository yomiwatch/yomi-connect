#!/usr/bin/env bash
# Tests for scripts/changelog.sh, on a throwaway CHANGELOG.md.
#
#     bash scripts/test/changelog_test.sh       (macOS or Linux)
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
SCRIPT=$HERE/../changelog.sh
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
export CHANGELOG=$WORK/CHANGELOG.md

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
assert_eq() { [[ $1 == "$2" ]] || fail_test "${3:-value}: expected"$'\n'"$1"$'\n'"--- got:"$'\n'"$2"; }

cat >"$CHANGELOG" <<'MD'
# Changelog

Intro.

## [Unreleased]

### New Features

#### Subtitles

- **Sidecars are used.** A `.srt` next to the video is picked up.

### Bug Fixes

- **Fixed the clock.** It showed UTC.


## [0.2.0] - 2026-11-01

### Bug Fixes

- **Fixed seeking.**
MD

test_case "notes for an unreleased version: the [Unreleased] entries, one heading level up"
assert_eq "## New Features

### Subtitles

- **Sidecars are used.** A \`.srt\` next to the video is picked up.

## Bug Fixes

- **Fixed the clock.** It showed UTC." "$("$SCRIPT" notes v0.3.0)" "notes"

test_case "notes for a released version: its own section"
assert_eq "## Bug Fixes

- **Fixed seeking.**" "$("$SCRIPT" notes 0.2.0)" "notes"

test_case "release moves [Unreleased] under the version and leaves an empty [Unreleased]"
"$SCRIPT" release v0.3.0 2026-12-09
assert_eq "## [Unreleased]

## [0.3.0] - 2026-12-09

### New Features" "$(sed -n '5,9p' "$CHANGELOG")" "changelog"
assert_eq "" "$("$SCRIPT" notes v0.4.0)" "notes for the next version"
assert_eq "## Bug Fixes

- **Fixed seeking.**" "$("$SCRIPT" notes v0.2.0)" "older section"

test_case "release of a version that has a section changes nothing"
before=$(cat "$CHANGELOG")
"$SCRIPT" release v0.3.0 2026-12-31
assert_eq "$before" "$(cat "$CHANGELOG")" "changelog"

test_case "errors"
printf '# Changelog\n' >"$CHANGELOG"
if err=$("$SCRIPT" release v1.0.0 2>&1); then fail_test "release without [Unreleased] succeeded"; fi
[[ $err == *"no [Unreleased] heading"* ]] || fail_test "error: $err"
if CHANGELOG=$WORK/missing.md "$SCRIPT" notes v1.0.0 2>/dev/null; then fail_test "missing file succeeded"; fi
if "$SCRIPT" nope v1.0.0 2>/dev/null; then fail_test "unknown command succeeded"; fi

printf '%d tests, %d failed\n' "$TESTS_RUN" "$TESTS_FAILED"
((TESTS_FAILED == 0))
