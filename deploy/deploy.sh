#!/usr/bin/env bash
# Manual deploy from a development machine (macOS or Linux) — for emergencies;
# normal deploys run from GitHub Actions on a published release.
#
#     deploy/deploy.sh --host 203.0.113.10 [--version v1.2.3] [--arch amd64|arm64]
#                      [--port 22] [--identity ~/.ssh/yomi-connect-deploy] [--skip-tests]
#
# Runs go vet and the tests, builds a static linux binary with the version
# embedded, and streams "<version> <sha256>" + the binary to the deploy user,
# whose forced command runs yomi-connect-activate (same as CI). The version
# defaults to `git describe --tags --dirty` (hyphens after the first become
# dots so that it passes activate's version check).
# Works with the bash 3.2 that ships with macOS.
set -euo pipefail

VERSION_RE='^v?[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$'

usage() {
	sed -n '5,6p' "$0" | sed 's/^# *//' >&2
	exit 2
}

host="" version="" arch="amd64" port="22" identity="$HOME/.ssh/yomi-connect-deploy" skip_tests=0
while [ $# -gt 0 ]; do
	case "$1" in
	--host) host=${2:-}; shift 2 || usage ;;
	--version) version=${2:-}; shift 2 || usage ;;
	--arch) arch=${2:-}; shift 2 || usage ;;
	--port) port=${2:-}; shift 2 || usage ;;
	--identity) identity=${2:-}; shift 2 || usage ;;
	--skip-tests) skip_tests=1; shift ;;
	-h | --help) usage ;;
	*) echo "unknown option: $1" >&2; usage ;;
	esac
done

[ -n "$host" ] || { echo "error: --host is required" >&2; usage; }
case "$arch" in amd64 | arm64) ;; *) echo "error: --arch must be amd64 or arm64" >&2; exit 2 ;; esac
[[ $port =~ ^[0-9]+$ ]] || { echo "error: --port must be a number" >&2; exit 2; }
[ -f "$identity" ] || { echo "error: SSH key $identity not found (--identity)" >&2; exit 2; }

repo=$(cd "$(dirname "$0")/.." && pwd)
cd "$repo"

if [ -z "$version" ]; then
	described=$(git describe --tags --match 'v[0-9]*' --dirty 2>/dev/null) ||
		{ echo "error: no v* tag found; pass --version" >&2; exit 2; }
	head=${described%%-*}
	if [ "$head" = "$described" ]; then
		version=$described
	else
		rest=${described#*-}
		version="$head-$(printf '%s' "$rest" | tr '-' '.')"
	fi
fi
[[ $version =~ $VERSION_RE ]] || { echo "error: version '$version' does not match $VERSION_RE" >&2; exit 2; }

if [ "$skip_tests" = 0 ]; then
	echo "==> go vet and tests"
	go vet ./...
	go test ./...
fi

out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
bin="$out/yomi-connect-$version-linux-$arch"
echo "==> building $version for linux/$arch"
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath \
	-ldflags "-s -w -X main.version=$version" -o "$bin" ./cmd/yomi-connect
if command -v sha256sum >/dev/null 2>&1; then
	sha=$(sha256sum "$bin" | cut -d' ' -f1)
else
	sha=$(shasum -a 256 "$bin" | cut -d' ' -f1)
fi
echo "    sha256 $sha"

echo "==> deploying to deploy@$host"
{
	printf '%s %s\n' "$version" "$sha"
	cat "$bin"
} | ssh -i "$identity" -o IdentitiesOnly=yes -p "$port" "deploy@$host" yomi-connect-activate
echo "==> done: $version is live on $host"
