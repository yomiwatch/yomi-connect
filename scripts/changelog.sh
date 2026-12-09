#!/usr/bin/env bash
# CHANGELOG.md: the release notes, written while working. New entries go
# under "## [Unreleased]"; a release moves them under its version.
#
#     scripts/changelog.sh notes VERSION
#     scripts/changelog.sh release VERSION [DATE]
#
# notes    prints the notes for VERSION (v1.2.3 or 1.2.3) as a GitHub release
#          description: its own section when CHANGELOG.md has one, else the
#          entries under [Unreleased] (a release made before the changelog
#          was rolled). Headings move up one level (### -> ##), so the
#          sections read as "## New Features" and so on. Prints nothing
#          when there are no entries.
# release  renames [Unreleased] to "[VERSION] - DATE" (DATE defaults to
#          today, UTC) and starts a new, empty [Unreleased] above it. Does
#          nothing when VERSION already has a section; fails when there is
#          no [Unreleased] heading.
#
# CHANGELOG=path overrides the file (tests).
set -euo pipefail

usage() { sed -n '2,19p' "$0" | sed 's/^# \{0,1\}//'; }
die() { echo "changelog.sh: $*" >&2; exit 1; }

[[ ${1:-} == -h || ${1:-} == --help ]] && { usage; exit 0; }
file=${CHANGELOG:-$(cd "$(dirname "$0")/.." && pwd)/CHANGELOG.md}
[[ $# -ge 2 ]] || { usage >&2; exit 2; }
cmd=$1 version=${2#v}
[[ -f $file ]] || die "$file not found"

# Prints the body of the section with this heading label ("Unreleased" or a
# version), without the heading itself and without leading and trailing
# blank lines.
section() {
	awk -v want="$1" '
		/^## \[/ {
			label = $0; sub(/^## \[/, "", label); sub(/\].*$/, "", label)
			if (inside) exit
			inside = (label == want)
			next
		}
		inside { print }
	' "$file" | sed -e '/./,$!d' | sed -e ':a' -e '/^\n*$/{$d;N;ba' -e '}'
}

has_section() { grep -q "^## \[$1\]" "$file"; }

case $cmd in
notes)
	if has_section "$version"; then body=$(section "$version"); else body=$(section Unreleased); fi
	[[ -z $body ]] && exit 0
	# Release descriptions start at ##: one heading level up.
	printf '%s\n' "$body" | sed -E 's/^#(#+ )/\1/'
	;;
release)
	has_section "$version" && exit 0
	has_section Unreleased || die "no [Unreleased] heading in $file"
	date=${3:-$(date -u +%Y-%m-%d)}
	tmp=$(mktemp)
	awk -v v="$version" -v d="$date" '
		!done && /^## \[Unreleased\]/ { print; print ""; print "## [" v "] - " d; done = 1; next }
		{ print }
	' "$file" >"$tmp"
	mv "$tmp" "$file"
	;;
*) usage >&2; exit 2 ;;
esac
