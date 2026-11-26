#!/usr/bin/env bash
# Manual deploy from a development machine (macOS or Linux) — for emergencies;
# normal deploys run from GitHub Actions on a published release.
#
#     deploy/deploy.sh --host 203.0.113.10 [--version v1.2.3] [--arch amd64|arm64] [--port 22]
#                      [--identity KEY] [--signing-key KEY] [--known-hosts FILE] [--skip-tests] [--force-dirty]
#
# Runs go vet and the tests, builds a static linux binary with the version
# embedded, signs it with your release signing key (ssh-keygen -Y sign,
# namespace yomi-connect-release; the passphrase is asked for, or the key is
# taken from ssh-agent when --signing-key names a .pub file), and streams
# "<version> <sha256> <signature>" + the binary to the deploy user, whose
# forced command runs yomi-connect-activate (same as CI).
#
# Defaults (also settable through the environment):
#   --identity     $YOMI_DEPLOY_IDENTITY or ~/.ssh/yomi-connect-manual-deploy
#   --signing-key  $YOMI_SIGNING_KEY     or ~/.ssh/yomi-connect-release
#   --known-hosts  $YOMI_KNOWN_HOSTS     or ~/.ssh/yomi-connect-known_hosts
#                  (the host key lines setup-vps.sh prints; the host key is
#                  never accepted on first use)
#
# The working tree must be clean (a deploy must be reproducible from a
# commit); --force-dirty deploys uncommitted changes anyway, and the version
# then ends in ".dirty". The version defaults to `git describe --tags --dirty`
# (hyphens after the first become dots so that it passes activate's version
# check). Works with the bash 3.2 that ships with macOS.
set -euo pipefail

VERSION_RE='^v?[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$'
NAMESPACE=yomi-connect-release

usage() {
	sed -n '5,6p' "$0" | sed 's/^# *//' >&2
	exit 2
}

host="" version="" arch="amd64" port="22" skip_tests=0 force_dirty=0
identity=${YOMI_DEPLOY_IDENTITY:-$HOME/.ssh/yomi-connect-manual-deploy}
signing_key=${YOMI_SIGNING_KEY:-$HOME/.ssh/yomi-connect-release}
known_hosts=${YOMI_KNOWN_HOSTS:-$HOME/.ssh/yomi-connect-known_hosts}
while [ $# -gt 0 ]; do
	case "$1" in
	--host) host=${2:-}; shift 2 || usage ;;
	--version) version=${2:-}; shift 2 || usage ;;
	--arch) arch=${2:-}; shift 2 || usage ;;
	--port) port=${2:-}; shift 2 || usage ;;
	--identity) identity=${2:-}; shift 2 || usage ;;
	--signing-key) signing_key=${2:-}; shift 2 || usage ;;
	--known-hosts) known_hosts=${2:-}; shift 2 || usage ;;
	--skip-tests) skip_tests=1; shift ;;
	--force-dirty) force_dirty=1; shift ;;
	-h | --help) usage ;;
	*) echo "unknown option: $1" >&2; usage ;;
	esac
done

[ -n "$host" ] || { echo "error: --host is required" >&2; usage; }
case "$arch" in amd64 | arm64) ;; *) echo "error: --arch must be amd64 or arm64" >&2; exit 2 ;; esac
[[ $port =~ ^[0-9]+$ ]] || { echo "error: --port must be a number" >&2; exit 2; }
[ -f "$identity" ] || { echo "error: SSH key $identity not found (--identity)" >&2; exit 2; }
[ -f "$signing_key" ] || { echo "error: release signing key $signing_key not found (--signing-key; its public key must be in RELEASE_SIGNING_PUBKEYS)" >&2; exit 2; }
[ -s "$known_hosts" ] || { echo "error: known_hosts file $known_hosts not found (--known-hosts): save the VPS_KNOWN_HOSTS lines printed by setup-vps.sh there" >&2; exit 2; }

repo=$(cd "$(dirname "$0")/.." && pwd)
cd "$repo"

if [ -n "$(git status --porcelain 2>/dev/null)" ]; then
	if [ "$force_dirty" = 1 ]; then
		echo "WARNING: deploying a working tree with uncommitted changes (--force-dirty)" >&2
	else
		echo "error: the working tree has uncommitted or untracked changes (git status); commit them, or pass --force-dirty" >&2
		exit 2
	fi
fi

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
else
	echo "WARNING: --skip-tests: deploying without running go vet and the tests" >&2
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

echo "==> signing with $signing_key"
ssh-keygen -q -Y sign -f "$signing_key" -n "$NAMESPACE" "$bin" ||
	{ echo "error: signing failed" >&2; exit 1; }
sig=$(base64 <"$bin.sig" | tr -d '\n')

echo "==> deploying to deploy@$host"
{
	printf '%s %s %s\n' "$version" "$sha" "$sig"
	cat "$bin"
} | ssh -i "$identity" -o IdentitiesOnly=yes \
	-o StrictHostKeyChecking=yes -o UserKnownHostsFile="$known_hosts" \
	-p "$port" "deploy@$host" yomi-connect-activate
echo "==> done: $version is live on $host"
