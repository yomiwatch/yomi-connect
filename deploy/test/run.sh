#!/usr/bin/env bash
# Runs shellcheck and all deploy/test/*_test.sh. On Linux it runs them
# directly; elsewhere (macOS) inside a debian:12 container (needs Docker).
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)

run_tests() {
	local t rc=0
	for t in "$here"/*_test.sh; do
		echo "== $(basename "$t")"
		bash "$t" || rc=1
	done
	return "$rc"
}

if command -v shellcheck >/dev/null 2>&1; then
	echo "== shellcheck"
	(cd "$repo" && shellcheck -x deploy/*.sh deploy/test/*.sh)
fi

if [[ $(uname -s) == Linux ]]; then
	run_tests
else
	docker run --rm --cap-add NET_ADMIN -v "$repo:/src:ro" -w /src debian:12 bash -c \
		'apt-get update -qq >/dev/null && apt-get install -y -qq openssh-client sudo procps sqlite3 age iptables git nsd >/dev/null && bash deploy/test/run.sh'
fi
