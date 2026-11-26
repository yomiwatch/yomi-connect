#!/usr/bin/env bash
# Deploys the Yomi TV app (the static build of yomi-tv) to the VPS, from a
# development machine (macOS or Linux):
#
#     deploy/deploy-tv.sh --host 203.0.113.10 [--site tv-app.yomi.watch] [--dist ../yomi-tv/dist]
#                         [--version V] [--build] [--user ADMIN] [--port 22] [--identity KEY] [--known-hosts FILE]
#     deploy/deploy-tv.sh --host 203.0.113.10 --list
#     deploy/deploy-tv.sh --host 203.0.113.10 --switch VERSION     # rollback
#
# Packs the dist directory (it must contain index.html), uploads it over SSH
# as the admin user and, with sudo, unpacks it to
# /var/www/yomi-tv/releases/<version>/ (root:root, files 0644, directories
# 0755; archives with absolute paths, `..` or links are refused), switches
# the `current` symlink that Caddy serves at TV_APP_HOST, and keeps the last 5
# releases (plus the previous one). The VPS needs TV_APP_HOST in vps.env
# (setup-vps.sh creates /var/www/yomi-tv/releases).
#
# --build      runs `npm run build` in the directory above --dist first
#              (without it the existing build is deployed as it is).
# --site HOST  afterwards fetches https://HOST/ from --host (curl --resolve, so
#              it works before DNS points there) and, after a deploy, checks
#              that it serves the new index.html. Without --site there is no
#              check.
# --version    defaults to <UTC time>-<git describe --tags --always --dirty of
#              the yomi-tv checkout>, e.g. 20261126T190400Z-5217a6f (only the
#              time when the dist is not in a git checkout). A version that
#              already exists on the VPS is refused (use --switch).
#
# Defaults (also settable through the environment):
#   --user         $YOMI_ADMIN_USER     or your local user name
#   --identity     $YOMI_ADMIN_IDENTITY or ssh's own choice (agent, ~/.ssh/config)
#   --known-hosts  $YOMI_KNOWN_HOSTS    or ~/.ssh/yomi-connect-known_hosts
#                  (the host key lines setup-vps.sh prints; the host key is
#                  never accepted on first use)
#   --dist         $YOMI_TV_DIST        or ../yomi-tv/dist next to this checkout
#   --site         $YOMI_TV_SITE        or none
#
# sudo runs in an SSH session with a terminal (ssh -t), so ADMIN_SUDO=password
# can ask for the password. Works with the bash 3.2 that ships with macOS.
set -euo pipefail

TV_VERSION_RE='^[0-9A-Za-z][0-9A-Za-z._+-]{0,79}$'

usage() {
	sed -n '5,8p' "$0" | sed 's/^# *//' >&2
	exit 2
}

die() {
	echo "error: $*" >&2
	exit 2
}

# ---------------------------------------------------------------------------
# Runs on the VPS as root, shipped as a script by helper_script.
#   tv_release install <archive> <version> | switch <version> | list
# YOMI_TV_ROOT overrides /var/www/yomi-tv (tests).
tv_release() {
	local root=${YOMI_TV_ROOT:-/var/www/yomi-tv} keep=5
	local releases re='^[0-9A-Za-z][0-9A-Za-z._+-]{0,79}$'
	local action=${1:-} version archive current previous names types entry d n
	releases=$root/releases
	fail() {
		printf 'error: %s\n' "$*" >&2
		exit 1
	}
	# activate <version>: atomically points `current` at the release.
	activate() {
		ln -sfn "releases/$1" "$root/.current.new"
		mv -Tf "$root/.current.new" "$root/current"
		echo "current -> releases/$1"
	}

	[[ -d $releases ]] || fail "$releases does not exist: set TV_APP_HOST in vps.env and re-run setup-vps.sh"
	current=$(readlink "$root/current" 2>/dev/null || true)
	current=${current#releases/}
	if [[ $action == install || $action == switch ]]; then
		exec 9>"$root/.lock"
		flock -n 9 || fail "another deploy-tv.sh is running"
	fi

	case $action in
	list)
		n=0
		# shellcheck disable=SC2045 # names are checked against the version pattern
		for d in $(ls -1t "$releases"); do
			[[ $d =~ $re && -d $releases/$d ]] || continue
			n=$((n + 1))
			if [[ $d == "$current" ]]; then entry='*'; else entry=' '; fi
			printf '%s %-48s %s\n' "$entry" "$d" "$(date -r "$releases/$d" '+%F %R')"
		done
		((n)) || echo "no releases yet"
		;;
	switch)
		version=${2:-}
		[[ $version =~ $re ]] || fail "invalid version '$version'"
		[[ -d $releases/$version && ! -L $releases/$version ]] || fail "no release $version (see --list)"
		[[ -f $releases/$version/index.html ]] || fail "release $version has no index.html"
		activate "$version"
		;;
	install)
		archive=${2:-} version=${3:-}
		[[ $version =~ $re ]] || fail "invalid version '$version'"
		[[ -f $archive ]] || fail "no archive $archive"
		[[ ! -e $releases/$version ]] || fail "release $version already exists: pick another --version, or --switch $version"
		# -P lists the names exactly as stored (no stripped leading /).
		names=$(tar -tzPf "$archive") || fail "not a gzipped tar archive"
		types=$(tar -tvzPf "$archive" | cut -c1)
		[[ -n $names ]] || fail "the archive is empty"
		[[ $(wc -l <<<"$names") == "$(wc -l <<<"$types")" ]] || fail "unexpected archive listing"
		while IFS= read -r entry; do
			case $entry in /*) fail "absolute path in the archive: $entry" ;; esac
			case /$entry/ in */../*) fail "'..' in the archive: $entry" ;; esac
		done <<<"$names"
		if grep -qv '^[-d]$' <<<"$types"; then
			fail "the archive may only hold regular files and directories (no links or devices)"
		fi
		TV_TMP=$releases/.$version.new
		# shellcheck disable=SC2064 # expand now: the locals are gone at exit
		trap "rm -rf -- '$TV_TMP'" EXIT
		rm -rf -- "$TV_TMP"
		mkdir -m 0755 -- "$TV_TMP"
		tar -xzf "$archive" -C "$TV_TMP" --no-same-owner --no-same-permissions --warning=no-unknown-keyword
		[[ -z $(find "$TV_TMP" ! -type f ! -type d) ]] || fail "the archive holds something other than files and directories"
		[[ -f $TV_TMP/index.html ]] || fail "the archive has no index.html at its top level"
		chown -R 0:0 "$TV_TMP"
		find "$TV_TMP" -type d -exec chmod 0755 {} +
		find "$TV_TMP" -type f -exec chmod 0644 {} +
		touch "$TV_TMP"
		mv -T -- "$TV_TMP" "$releases/$version"
		previous=$current
		activate "$version"
		n=0
		# shellcheck disable=SC2045 # names are checked against the version pattern
		for d in $(ls -1t "$releases"); do
			[[ $d =~ $re ]] || continue
			n=$((n + 1))
			if ((n > keep)) && [[ $d != "$version" && $d != "$previous" ]]; then
				rm -rf -- "${releases:?}/$d"
				echo "removed old release $d"
			fi
		done
		;;
	*) fail "usage: tv_release install <archive> <version> | switch <version> | list" ;;
	esac
}

# The script that runs on the VPS: tv_release and a call to it.
helper_script() {
	printf '#!/usr/bin/env bash\n# deploy-tv.sh helper (temporary)\nset -euo pipefail\n'
	declare -f tv_release
	# shellcheck disable=SC2016 # literal "$@" for the helper
	printf 'tv_release "$@"\n'
}

is_ip() {
	[[ $1 =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ || ($1 == *:* && $1 =~ ^[0-9A-Fa-f:]+$) ]]
}

# Set by main, used by the EXIT trap.
TMP="" DEST="" SSH_OPTS=()
cleanup() {
	[ -n "$TMP" ] || return 0
	[ ! -S "$TMP/ssh" ] || ssh "${SSH_OPTS[@]}" -O exit "$DEST" >/dev/null 2>&1 || true
	rm -rf "$TMP"
}

# ---------------------------------------------------------------------------

main() {
	local host="" version="" port=22 build=0 action=install switch_to=""
	local site=${YOMI_TV_SITE:-} dist=${YOMI_TV_DIST:-}
	local user=${YOMI_ADMIN_USER:-$(id -un)}
	local identity=${YOMI_ADMIN_IDENTITY:-}
	local known_hosts=${YOMI_KNOWN_HOSTS:-$HOME/.ssh/yomi-connect-known_hosts}
	local repo
	repo=$(cd "$(dirname "$0")/.." && pwd)
	[ -n "$dist" ] || dist="$repo/../yomi-tv/dist"

	while [ $# -gt 0 ]; do
		case "$1" in
		--host) host=${2:-}; shift 2 || usage ;;
		--site) site=${2:-}; shift 2 || usage ;;
		--dist) dist=${2:-}; shift 2 || usage ;;
		--version) version=${2:-}; shift 2 || usage ;;
		--user) user=${2:-}; shift 2 || usage ;;
		--port) port=${2:-}; shift 2 || usage ;;
		--identity) identity=${2:-}; shift 2 || usage ;;
		--known-hosts) known_hosts=${2:-}; shift 2 || usage ;;
		--build) build=1; shift ;;
		--list)
			[ "$action" = install ] || die "--list and --switch exclude each other"
			action=list; shift ;;
		--switch)
			[ "$action" = install ] || die "--list and --switch exclude each other"
			action=switch switch_to=${2:-}; shift 2 || usage ;;
		-h | --help) usage ;;
		*) echo "unknown option: $1" >&2; usage ;;
		esac
	done

	[ -n "$host" ] || { echo "error: --host is required" >&2; usage; }
	[[ $host =~ ^[0-9A-Za-z][0-9A-Za-z.:-]*$ ]] || die "--host must be an IP address or host name"
	[[ $port =~ ^[0-9]+$ ]] || die "--port must be a number"
	[[ $user =~ ^[a-z_][a-z0-9_-]{0,31}$ ]] || die "--user must be a user name (the ADMIN_USER of vps.env)"
	[ -z "$site" ] || [[ $site =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$ ]] ||
		die "--site must be a lowercase host name like tv-app.yomi.watch"
	[ -z "$identity" ] || [ -f "$identity" ] || die "SSH key $identity not found (--identity)"
	[ -s "$known_hosts" ] || die "known_hosts file $known_hosts not found (--known-hosts): save the VPS_KNOWN_HOSTS lines printed by setup-vps.sh there"
	if [ "$action" = switch ]; then
		[[ $switch_to =~ $TV_VERSION_RE ]] || die "invalid version '$switch_to' for --switch (see --list)"
	fi
	[ "$action" = install ] || [ "$build" = 0 ] || die "--build only goes with a deploy"

	TMP=$(mktemp -d)
	local tmp=$TMP
	# One SSH connection (ControlMaster) for all steps: one login, one prompt.
	SSH_OPTS=(-o StrictHostKeyChecking=yes -o UserKnownHostsFile="$known_hosts" -p "$port"
		-o ControlMaster=auto -o ControlPath="$tmp/ssh" -o ControlPersist=60)
	[ -z "$identity" ] || SSH_OPTS+=(-i "$identity" -o IdentitiesOnly=yes)
	DEST="$user@$host"
	local dest=$DEST
	trap cleanup EXIT

	local archive=/dev/null
	if [ "$action" = install ]; then
		if [ "$build" = 1 ]; then
			echo "==> npm run build in $(dirname "$dist")"
			(cd "$(dirname "$dist")" && npm run build)
		fi
		[ -d "$dist" ] || die "dist directory $dist not found (--dist; build it with npm run build in yomi-tv, or pass --build)"
		dist=$(cd "$dist" && pwd)
		[ -f "$dist/index.html" ] || die "$dist has no index.html (--dist must be the yomi-tv build output)"
		if [ -z "$version" ]; then
			local desc
			desc=$(git -C "$(dirname "$dist")" describe --tags --always --dirty 2>/dev/null | tr -c 'A-Za-z0-9._+\n-' '-' || true)
			version=$(date -u +%Y%m%dT%H%M%SZ)${desc:+-$desc}
		fi
		[[ $version =~ $TV_VERSION_RE ]] || die "version '$version' does not match $TV_VERSION_RE"

		archive="$tmp/release.tar.gz"
		echo "==> packing $dist"
		if tar --version 2>/dev/null | grep -q bsdtar; then
			# No AppleDouble (._*) files, extended attributes or ACLs.
			COPYFILE_DISABLE=1 tar -czf "$archive" --no-xattrs --no-acls --no-mac-metadata --no-fflags -C "$dist" .
		else
			tar -czf "$archive" --no-xattrs --no-acls -C "$dist" .
		fi
	fi

	echo "==> uploading to $dest"
	local helper_b64 remote_dir
	helper_b64=$(helper_script | base64 | tr -d '\n')
	# shellcheck disable=SC2029 # expanded locally on purpose (base64 only)
	remote_dir=$(ssh "${SSH_OPTS[@]}" "$dest" \
		"umask 077 && d=\$(mktemp -d /tmp/yomi-tv-deploy.XXXXXXXX) && printf '%s' '$helper_b64' | base64 -d >\"\$d/helper.sh\" && cat >\"\$d/release.tar.gz\" && echo \"\$d\"" <"$archive")
	[[ $remote_dir =~ ^/tmp/yomi-tv-deploy\.[A-Za-z0-9]+$ ]] || die "unexpected answer from the VPS: '$remote_dir'"

	local args sudo=sudo tty=-T
	case $action in
	install) args="install $remote_dir/release.tar.gz $version" ;;
	switch) args="switch $switch_to" ;;
	list) args=list sudo="" ;;
	esac
	[ ! -t 0 ] || tty=-t
	[ "$action" = list ] || echo "==> $action on $host (sudo)"
	# shellcheck disable=SC2029 # checked values, expanded locally on purpose
	ssh "${SSH_OPTS[@]}" "$tty" "$dest" "$sudo bash $remote_dir/helper.sh $args; rc=\$?; rm -rf $remote_dir; exit \$rc"
	[ "$action" != list ] || return 0

	if [ -z "$site" ]; then
		echo "==> done: ${version:-$switch_to} is live on $host (no --site: not checked over https)"
		return 0
	fi
	local resolve=()
	if is_ip "$host"; then
		if [[ $host == *:* ]]; then resolve=(--resolve "$site:443:[$host]"); else resolve=(--resolve "$site:443:$host"); fi
	fi
	echo "==> checking https://$site/"
	curl -fsS --max-time 20 ${resolve[@]+"${resolve[@]}"} -o "$tmp/index.html" "https://$site/" ||
		{ echo "error: https://$site/ does not answer (is TV_APP_HOST=$site set in vps.env?)" >&2; exit 1; }
	if [ "$action" = install ] && ! cmp -s "$tmp/index.html" "$dist/index.html"; then
		echo "error: https://$site/ does not serve the index.html just deployed" >&2
		exit 1
	fi
	echo "==> done: ${version:-$switch_to} is live at https://$site/"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
	main "$@"
fi
