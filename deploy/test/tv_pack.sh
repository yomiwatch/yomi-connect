#!/usr/bin/env bash
# pack_dist for the tests of tv-activate.sh: a copy of the packing in
# yomi-tv's scripts/deploy-tv.sh, the archive format yomi-tv-activate expects
# (its release workflow makes the same with GNU tar). Sourced, not run.
# shellcheck disable=SC2034 # ARCHIVE_TIME is used by pack_dist

# Fixed time of every archive entry (1980-01-01, UTC): the same dist gives
# the same archive. The VPS gives the files the install time.
ARCHIVE_TIME=198001010000.00

die() {
	echo "error: $*" >&2
	exit 2
}

# pack_dist <dist> <out.tar.gz> <work dir>: a deterministic gzipped ustar
# archive of the dist directory, entries "./", "./index.html", ...
pack_dist() {
	local dist=$1 out=$2 stage=$3/stage list=$3/files
	if [ -n "$(find "$dist" ! -type f ! -type d)" ]; then
		die "$dist holds something other than files and directories (links?); the VPS refuses those"
	fi
	mkdir "$stage"
	cp -R "$dist/." "$stage/"
	find "$stage" -type d -exec chmod 0755 {} +
	find "$stage" -type f -exec chmod 0644 {} +
	TZ=UTC find "$stage" -exec touch -t "$ARCHIVE_TIME" {} +
	(cd "$stage" && find . -print | LC_ALL=C sort) >"$list"
	if tar --version 2>/dev/null | grep -q 'GNU tar'; then
		tar --format=ustar --owner=0 --group=0 --numeric-owner --no-recursion \
			-C "$stage" -cf - -T "$list" | gzip -n -9 >"$out"
	else
		# bsdtar (macOS): no AppleDouble (._*) files, extended attributes or ACLs.
		COPYFILE_DISABLE=1 tar --format ustar --uid 0 --gid 0 --uname root --gname root --no-recursion \
			--no-xattrs --no-acls --no-mac-metadata --no-fflags \
			-C "$stage" -cf - -T "$list" | gzip -n -9 >"$out"
	fi
}
