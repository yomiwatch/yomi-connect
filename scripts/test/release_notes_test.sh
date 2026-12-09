#!/usr/bin/env bash
# Tests for scripts/release-notes.sh, on a throwaway repository.
#
#     bash scripts/test/release_notes_test.sh       (macOS or Linux)
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
SCRIPT=$HERE/../release-notes.sh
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
assert_eq() { [[ $1 == "$2" ]] || fail_test "${3:-value}: expected"$'\n'"$1"$'\n'"--- got:"$'\n'"$2"; }
assert_contains() { [[ $1 == *"$2"* ]] || fail_test "${3:-output} does not contain '$2'"$'\n'"--- ${3:-output}:"$'\n'"$1"; }

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
cd "$WORK"
git init -q -b main
git config user.name Test
git config user.email test@example.invalid
git remote add origin git@github.com:example/tv.git
commit() { git commit -q --allow-empty -m "$1"; }

commit "Initial"
git tag v0.1.0-rc.1
git tag v0.1.0
git tag v0.2.0
commit "Player: resume where you left off"
commit "Docs: release notes"
git tag v0.3.0-rc.1
commit "Fix the clock: it showed UTC"
commit "TV app: back key closes the menu"
commit "player: smoother seeking"
commit "README: badges"
git checkout -q -b side
commit "Side: branch work"
git checkout -q main
git merge -q --no-ff -m "Merge branch 'side'" side

test_case "groups by prefix since the highest release tag, merges left out"
out=$("$SCRIPT" --tag v0.3.0)
expected='### Player

- resume where you left off
- smoother seeking

### TV app

- back key closes the menu

### Side

- branch work

### Documentation

- release notes
- badges

### Other

- Fix the clock: it showed UTC

**Full Changelog**: https://github.com/example/tv/compare/v0.2.0...v0.3.0'
assert_eq "$expected" "$out" "notes"

test_case "link from a tag given as --to, and --from"
git tag v0.3.0
out=$("$SCRIPT" --from v0.3.0-rc.1 --to v0.3.0)
assert_contains "$out" "compare/v0.3.0-rc.1...v0.3.0"
[[ $out != *"release notes"* ]] || fail_test "commits before --from are listed"

test_case "--link-only prints only the link"
out=$("$SCRIPT" --link-only --from v0.3.0-rc.1 --to v0.3.0)
assert_eq "**Full Changelog**: https://github.com/example/tv/compare/v0.3.0-rc.1...v0.3.0" "$out" "link"

test_case "no link for an untagged HEAD"
commit "Grid: wider posters"
out=$("$SCRIPT")
[[ $out != *"Full Changelog"* ]] || fail_test "link without a tag"
assert_contains "$out" "- wider posters"

test_case "errors"
if err=$("$SCRIPT" --from nope 2>&1); then fail_test "--from nope succeeded"; fi
assert_contains "$err" "'nope' is not a commit"
if err=$("$SCRIPT" --to v0.1.0 2>&1); then fail_test "no earlier tag succeeded"; fi
assert_contains "$err" "pass --from"
if err=$("$SCRIPT" --from HEAD 2>&1); then fail_test "empty range succeeded"; fi
assert_contains "$err" "no commits"

printf '%d tests, %d failed\n' "$TESTS_RUN" "$TESTS_FAILED"
((TESTS_FAILED == 0))
