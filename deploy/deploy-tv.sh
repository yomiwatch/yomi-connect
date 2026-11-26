#!/usr/bin/env bash
# Manual deploy of the Yomi TV app (the static yomi-tv build) from a
# development machine (macOS or Linux) — for emergencies; normal deploys run
# from GitHub Actions on a published yomi-tv release.
#
#     deploy/deploy-tv.sh --host 203.0.113.10 [--tv-dir ../yomi-tv] [--build] [--skip-tests] [--version v1.2.3]
#                         [--port 22] [--identity KEY] [--signing-key KEY] [--known-hosts FILE] [--force-dirty]
#     deploy/deploy-tv.sh --host 203.0.113.10 --list [--user ADMIN] [--admin-identity KEY]
#     deploy/deploy-tv.sh --host 203.0.113.10 --switch VERSION [--user ADMIN] [--admin-identity KEY]
#
# Deploy: packs <tv-dir>/dist into a deterministic tar.gz (sorted names,
# fixed times, owner 0, modes 0644/0755), signs it with your release signing
# key (ssh-keygen -Y sign, namespace yomi-tv-release; the passphrase is asked
# for, or the key is taken from ssh-agent when --signing-key names a .pub
# file) and streams "<version> <sha256> <signature>" + the archive to the
# deploy-tv user, whose forced command runs yomi-tv-activate (same as CI). No
# sudo password: the VPS verifies the signature, installs the release,
# switches `current` and checks that Caddy serves it (rolling back if not).
#
# --build       runs `npm test` (unless --skip-tests) and `npm run build` in
#               the yomi-tv checkout first; without it the existing dist is
#               deployed as it is.
# --version     defaults to <git describe of the checkout>-manual.<UTC time>
#               (hyphens after the first become dots), e.g.
#               v0.2.0-manual.20261126T190400Z or
#               v0.2.0-3.g5217a6f.manual.20261126T190400Z; without a v* tag
#               v<package.json version>-g<commit>.manual.<time>. It must look
#               like v1.2.3[-suffix]; an existing version is refused.
# --list, --switch  log in as the admin (ssh -t, sudo may ask for the
#               password) and run sudo yomi-tv-activate --list / --switch
#               (rollback, also to releases of the old deploy-tv.sh).
#
# The yomi-tv working tree must be clean (a deploy must be reproducible from
# a commit); --force-dirty deploys anyway, and the version then has ".dirty".
#
# Defaults (also settable through the environment):
#   --tv-dir          $YOMI_TV_DIR            or ../yomi-tv next to this checkout
#   --identity        $YOMI_TV_DEPLOY_IDENTITY or ~/.ssh/yomi-tv-manual-deploy
#   --signing-key     $YOMI_TV_SIGNING_KEY    or $YOMI_SIGNING_KEY or ~/.ssh/yomi-connect-release
#   --known-hosts     $YOMI_KNOWN_HOSTS       or ~/.ssh/yomi-connect-known_hosts
#                     (the host key lines setup-vps.sh prints; the host key is
#                     never accepted on first use)
#   --user            $YOMI_ADMIN_USER        or your local user name
#   --admin-identity  $YOMI_ADMIN_IDENTITY    or ssh's own choice
# Works with the bash 3.2 that ships with macOS.
set -euo pipefail

VERSION_RE='^v?[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$'
# --switch also accepts the names of releases installed by the old deploy-tv.sh.
RELEASE_NAME_RE='^[0-9A-Za-z][0-9A-Za-z._+-]{0,79}$'
NAMESPACE=yomi-tv-release
DEPLOY_USER=deploy-tv
# Fixed time of every archive entry (1980-01-01, UTC): the same dist gives
# the same archive. The VPS gives the files the install time.
ARCHIVE_TIME=198001010000.00

usage() {
	sed -n '6,9p' "$0" | sed 's/^# *//' >&2
	exit 2
}

die() {
	echo "error: $*" >&2
	exit 2
}

sha256_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	else
		shasum -a 256 "$1" | cut -d' ' -f1
	fi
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

# default_version <tv dir> <dirty 0|1>: see --version above.
default_version() {
	local dir=$1 described head rest pkg sha stamp base
	stamp=$(date -u +%Y%m%dT%H%M%SZ)
	if described=$(git -C "$dir" describe --tags --match 'v[0-9]*' --dirty 2>/dev/null); then
		head=${described%%-*}
		if [ "$head" = "$described" ]; then
			base=$described
		else
			rest=${described#*-}
			base="$head-$(printf '%s' "$rest" | tr '-' '.')"
		fi
	else
		pkg=$(sed -n 's/^[[:space:]]*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$dir/package.json" 2>/dev/null | head -n 1)
		[[ $pkg =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "no v* tag in $dir and no plain version in its package.json; pass --version"
		sha=$(git -C "$dir" rev-parse --short HEAD 2>/dev/null) || die "$dir is not a git checkout; pass --version"
		base="v$pkg-g$sha"
		[ "$2" = 0 ] || base="$base.dirty"
	fi
	case $base in
	*-*) printf '%s.manual.%s' "$base" "$stamp" ;;
	*) printf '%s-manual.%s' "$base" "$stamp" ;;
	esac
}

main() {
	local host="" version="" port=22 build=0 skip_tests=0 force_dirty=0 action=deploy switch_to=""
	local repo tv_dir identity signing_key known_hosts user admin_identity
	repo=$(cd "$(dirname "$0")/.." && pwd)
	tv_dir=${YOMI_TV_DIR:-$repo/../yomi-tv}
	identity=${YOMI_TV_DEPLOY_IDENTITY:-$HOME/.ssh/yomi-tv-manual-deploy}
	signing_key=${YOMI_TV_SIGNING_KEY:-${YOMI_SIGNING_KEY:-$HOME/.ssh/yomi-connect-release}}
	known_hosts=${YOMI_KNOWN_HOSTS:-$HOME/.ssh/yomi-connect-known_hosts}
	user=${YOMI_ADMIN_USER:-$(id -un)}
	admin_identity=${YOMI_ADMIN_IDENTITY:-}

	while [ $# -gt 0 ]; do
		case "$1" in
		--host) host=${2:-}; shift 2 || usage ;;
		--tv-dir) tv_dir=${2:-}; shift 2 || usage ;;
		--version) version=${2:-}; shift 2 || usage ;;
		--port) port=${2:-}; shift 2 || usage ;;
		--identity) identity=${2:-}; shift 2 || usage ;;
		--signing-key) signing_key=${2:-}; shift 2 || usage ;;
		--known-hosts) known_hosts=${2:-}; shift 2 || usage ;;
		--user) user=${2:-}; shift 2 || usage ;;
		--admin-identity) admin_identity=${2:-}; shift 2 || usage ;;
		--build) build=1; shift ;;
		--skip-tests) skip_tests=1; shift ;;
		--force-dirty) force_dirty=1; shift ;;
		--list)
			[ "$action" = deploy ] || die "--list and --switch exclude each other"
			action=list; shift ;;
		--switch)
			[ "$action" = deploy ] || die "--list and --switch exclude each other"
			action=switch switch_to=${2:-}; shift 2 || usage ;;
		-h | --help) usage ;;
		*) echo "unknown option: $1" >&2; usage ;;
		esac
	done

	[ -n "$host" ] || { echo "error: --host is required" >&2; usage; }
	[[ $host =~ ^[0-9A-Za-z][0-9A-Za-z.:-]*$ ]] || die "--host must be an IP address or host name"
	[[ $port =~ ^[0-9]+$ ]] || die "--port must be a number"
	[ -s "$known_hosts" ] || die "known_hosts file $known_hosts not found (--known-hosts): save the VPS_KNOWN_HOSTS lines printed by setup-vps.sh there"
	local ssh_opts=(-o StrictHostKeyChecking=yes -o UserKnownHostsFile="$known_hosts" -p "$port")

	if [ "$action" != deploy ]; then
		[ "$build" = 0 ] && [ -z "$version" ] || die "--build and --version only go with a deploy"
		[[ $user =~ ^[a-z_][a-z0-9_-]{0,31}$ ]] || die "--user must be a user name (the ADMIN_USER of vps.env)"
		[ -z "$admin_identity" ] || [ -f "$admin_identity" ] || die "SSH key $admin_identity not found (--admin-identity)"
		[ -z "$admin_identity" ] || ssh_opts+=(-i "$admin_identity" -o IdentitiesOnly=yes)
		local args=--list tty=-T
		if [ "$action" = switch ]; then
			[[ $switch_to =~ $RELEASE_NAME_RE && $switch_to != *..* ]] || die "invalid version '$switch_to' for --switch (see --list)"
			args="--switch $switch_to"
		fi
		[ ! -t 0 ] || tty=-t
		# shellcheck disable=SC2029 # checked values, expanded locally on purpose
		ssh "${ssh_opts[@]}" "$tty" "$user@$host" "sudo /usr/local/sbin/yomi-tv-activate $args"
		return 0
	fi

	[ -f "$identity" ] || die "SSH key $identity not found (--identity; its .pub must be in TV_DEPLOY_PUBKEYS)"
	[ -f "$signing_key" ] || die "release signing key $signing_key not found (--signing-key; its public key must be in TV_RELEASE_SIGNING_PUBKEYS)"
	[ -d "$tv_dir" ] || die "yomi-tv checkout $tv_dir not found (--tv-dir)"
	tv_dir=$(cd "$tv_dir" && pwd)

	local dirty=0
	if [ -n "$(git -C "$tv_dir" status --porcelain 2>/dev/null)" ]; then
		dirty=1
		if [ "$force_dirty" = 1 ]; then
			echo "WARNING: deploying a yomi-tv working tree with uncommitted changes (--force-dirty)" >&2
		else
			die "the yomi-tv working tree ($tv_dir) has uncommitted or untracked changes (git status); commit them, or pass --force-dirty"
		fi
	fi
	[ -n "$version" ] || version=$(default_version "$tv_dir" "$dirty")
	[[ $version =~ $VERSION_RE && $version != *..* ]] || die "version '$version' does not match $VERSION_RE"

	if [ "$build" = 1 ]; then
		if [ "$skip_tests" = 0 ]; then
			echo "==> npm test in $tv_dir"
			(cd "$tv_dir" && npm test)
		else
			echo "WARNING: --skip-tests: building without running the tests" >&2
		fi
		echo "==> npm run build in $tv_dir"
		(cd "$tv_dir" && npm run build)
	fi
	local dist=$tv_dir/dist
	[ -f "$dist/index.html" ] || die "$dist has no index.html (build it with npm run build in yomi-tv, or pass --build)"

	local work
	work=$(mktemp -d)
	# shellcheck disable=SC2064 # expand now: $work is local
	trap "rm -rf '$work'" EXIT
	local tgz="$work/yomi-tv-$version.tar.gz" sha sig
	echo "==> packing $dist"
	pack_dist "$dist" "$tgz" "$work"
	sha=$(sha256_file "$tgz")
	echo "    $version, sha256 $sha"

	echo "==> signing with $signing_key"
	ssh-keygen -q -Y sign -f "$signing_key" -n "$NAMESPACE" "$tgz" ||
		{ echo "error: signing failed" >&2; exit 1; }
	sig=$(base64 <"$tgz.sig" | tr -d '\n')

	echo "==> deploying to $DEPLOY_USER@$host"
	{
		printf '%s %s %s\n' "$version" "$sha" "$sig"
		cat "$tgz"
	} | ssh "${ssh_opts[@]}" -i "$identity" -o IdentitiesOnly=yes "$DEPLOY_USER@$host" yomi-tv-activate
	echo "==> done: $version is live on $host"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
	main "$@"
fi
