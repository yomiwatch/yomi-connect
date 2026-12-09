#!/usr/bin/env bash
# The fallback for the release notes when CHANGELOG.md has no entries for a
# release (scripts/changelog.sh): a draft from the commits since the
# previous release, grouped
# by the "Area: what changed" prefix of the commit subjects. GitHub's
# "Generate release notes" lists merged pull requests only, and this
# repository commits to main directly, so it has nothing to list.
#
#     scripts/release-notes.sh [--link-only] [--from REF] [--to REF] [--tag NAME]
#
# --from  the previous release; defaults to the latest tag before --to that
#         is not a prerelease (no hyphen, so v0.2.0 and not v0.3.0-rc.1),
#         the highest version when several tags share that commit
# --to    the end of the range; defaults to HEAD
# --tag   the name of the new release, for the compare link; defaults to
#         --to when that is a tag (no link for an untagged HEAD)
# --link-only  print only the Full Changelog link (under notes from
#         CHANGELOG.md)
#
# Prints Markdown: one section per prefix (compared case-insensitively;
# "Docs", "README" and "Plan" go together under Documentation), subjects
# without a short prefix under Other, merge commits left out. Edit the
# draft before publishing, for example:
#
#     scripts/release-notes.sh --tag v0.3.0 > /tmp/notes.md
#     $EDITOR /tmp/notes.md
#     gh release create v0.3.0 --notes-file /tmp/notes.md
set -euo pipefail

usage() { sed -n '2,27p' "$0" | sed 's/^# \{0,1\}//'; }

from="" to="HEAD" tag="" link_only=""
while (($#)); do
	case $1 in
	--link-only) link_only=1; shift ;;
	--from) from=${2:?--from needs a ref}; shift 2 ;;
	--to) to=${2:?--to needs a ref}; shift 2 ;;
	--tag) tag=${2:?--tag needs a name}; shift 2 ;;
	-h | --help) usage; exit 0 ;;
	*) echo "release-notes.sh: unknown argument '$1'" >&2; usage >&2; exit 2 ;;
	esac
done

git rev-parse --verify --quiet "$to^{commit}" >/dev/null || {
	echo "release-notes.sh: '$to' is not a commit" >&2
	exit 1
}
if [[ -z $from ]]; then
	# The tag on $to itself does not count: start from its parent.
	base=$(git describe --tags --abbrev=0 --exclude '*-*' "$to^" 2>/dev/null) || {
		echo "release-notes.sh: no earlier release tag before '$to'; pass --from" >&2
		exit 1
	}
	# Several tags can share that commit (v0.1.0 and v0.2.0 do): take the
	# highest version.
	from=$(git tag --points-at "$base^{commit}" | grep -v -- - | sort -V | tail -n 1)
fi
git rev-parse --verify --quiet "$from^{commit}" >/dev/null || {
	echo "release-notes.sh: '$from' is not a commit" >&2
	exit 1
}
if [[ -z $tag ]] && git show-ref --verify --quiet "refs/tags/$to"; then
	tag=$to
fi

if [[ -z $link_only ]]; then
	subjects=$(git log --reverse --no-merges --format='%s' "$from..$to")
	if [[ -z $subjects ]]; then
		echo "release-notes.sh: no commits between '$from' and '$to'" >&2
		exit 1
	fi

	printf '%s\n' "$subjects" | awk '
		{
			area = "Other"; text = $0
			i = index($0, ": ")
			# A prefix is at most two words before the first ": ".
			if (i > 1) {
				p = substr($0, 1, i - 1)
				if (split(p, w, " ") <= 2) { area = p; text = substr($0, i + 2) }
			}
			key = tolower(area)
			if (key == "docs" || key == "readme" || key == "plan") { key = "documentation"; area = "Documentation" }
			if (!(key in name)) { name[key] = area; order[++n] = key }
			items[key] = items[key] "- " text "\n"
		}
		END {
			# Areas in order of first appearance; Documentation and Other last.
			for (k = 1; k <= n; k++) {
				key = order[k]
				if (key != "documentation" && key != "other") printf "### %s\n\n%s\n", name[key], items[key]
			}
			if ("documentation" in items) printf "### Documentation\n\n%s\n", items["documentation"]
			if ("other" in items) printf "### Other\n\n%s\n", items["other"]
		}
	'
fi

if [[ -n $tag ]]; then
	repo=$(git remote get-url origin 2>/dev/null | sed -E 's#^(git@github\.com:|https://github\.com/)##; s#\.git$##')
	if [[ $repo == */* ]]; then
		printf '**Full Changelog**: https://github.com/%s/compare/%s...%s\n' "$repo" "$from" "$tag"
	fi
fi
