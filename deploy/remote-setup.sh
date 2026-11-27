#!/usr/bin/env bash
# Runs the server setup on a VPS from this checkout, in one command:
#
#     deploy/remote-setup.sh                 # primary: deploy/vps.env, setup-vps.sh
#     deploy/remote-setup.sh --secondary     # own secondary: deploy/secondary.env, setup-secondary.sh
#     deploy/remote-setup.sh --user root     # the first run on a fresh VPS
#
# 1. Checks the config here (setup-*.sh --check), so a typo stops before
#    anything is copied.
# 2. Copies the files into a fresh directory on the VPS and only then replaces
#    the old one (~/yomi-connect-deploy, or ~/yomi-secondary), so a re-run
#    never runs old files or a copy nested inside the old one.
# 3. Runs the setup there over ssh -t (with sudo unless the user is root), so
#    it can ask before hardening sshd.
#
# The host and the user default to VPS_IPV4 and ADMIN_USER in the config. The
# secondary gets only what setup-secondary.sh needs, never the primary's
# vps.env.
#
# Options:
#   --secondary      set up the secondary name server instead of the primary
#   --config FILE    configuration (default: deploy/vps.env or deploy/secondary.env)
#   --host HOST      address to log in to (default: VPS_IPV4 in the config)
#   --user USER      user to log in as (default: ADMIN_USER in the config)
#   --port PORT      SSH port (default: ssh's own)
#   --identity KEY   SSH key (default: ssh's own choice)
#   --yes            passed to the setup: do not ask before hardening sshd
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

die() {
	printf 'ERROR: %s\n' "$*" >&2
	exit 1
}

usage() {
	sed -n '2,/^set -euo/p' "${BASH_SOURCE[0]}" | sed '$d; s/^# \{0,1\}//'
}

secondary=0 config="" host="" user="" yes=0
ssh_opts=()
# ssh with the options, without bash 3.2's "unbound variable" for an empty
# array. The remote commands expand here on purpose (fixed names only).
# shellcheck disable=SC2029
ssh_run() { ssh ${ssh_opts[@]+"${ssh_opts[@]}"} "$@"; }
while (($#)); do
	case $1 in
	--secondary) secondary=1; shift ;;
	--config | --host | --user | --port | --identity)
		[[ $# -ge 2 && -n $2 ]] || die "$1 needs a value"
		case $1 in
		--config) config=$2 ;;
		--host) host=$2 ;;
		--user) user=$2 ;;
		--port) ssh_opts+=(-p "$2") ;;
		--identity) ssh_opts+=(-i "$2") ;;
		esac
		shift 2
		;;
	--yes) yes=1; shift ;;
	-h | --help) usage; exit 0 ;;
	*) usage >&2; exit 2 ;;
	esac
done

if ((secondary)); then
	script=setup-secondary.sh dir=yomi-secondary env_name=secondary.env
	# Only what setup-secondary.sh needs: it sources setup-vps.sh and uses its
	# templates in files/.
	parts=(setup-vps.sh setup-secondary.sh files)
else
	script=setup-vps.sh dir=yomi-connect-deploy env_name=vps.env
	# Everything setup-vps.sh may install, without the tests and without any
	# *.env (only the chosen config goes, below).
	parts=()
	for p in "$here"/*; do
		p=${p##*/}
		[[ $p == test || $p == *.env ]] || parts+=("$p")
	done
fi
config=${config:-$here/$env_name}
[[ -f $config ]] || die "config file $config not found (copy deploy/$env_name.example to deploy/$env_name and fill it in)"

# 1. The config, checked here.
bash "$here/$script" --check --config "$config" || die "fix $config first; nothing was copied"
read -r cfg_host cfg_user < <(
	# shellcheck disable=SC1090
	source "$config"
	printf '%s %s\n' "${VPS_IPV4:-}" "${ADMIN_USER:-}"
)
host=${host:-$cfg_host}
user=${user:-$cfg_user}
[[ -n $host && -n $user ]] || die "no host or user (VPS_IPV4 and ADMIN_USER in $config, or --host and --user)"
dest=$user@$host

# 2. The files, into a fresh directory that then replaces the old one. A
# staging directory, so the config (it holds secrets) is never in a world-
# readable place; ustar and COPYFILE_DISABLE keep macOS metadata out.
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
for p in "${parts[@]}"; do cp -R "$here/$p" "$stage/"; done
cp "$config" "$stage/$env_name"
chmod 600 "$stage/$env_name"
echo "==> copying to $dest:$dir"
COPYFILE_DISABLE=1 tar -C "$stage" --format=ustar -cf - . |
	ssh_run "$dest" "set -e; rm -rf $dir.new; mkdir -m 700 $dir.new; tar -C $dir.new --no-same-owner -xf -; rm -rf $dir; mv $dir.new $dir"

# 3. The setup, there.
run="bash $dir/$script"
if ((yes)); then run+=" --yes"; fi
[[ $user == root ]] || run="sudo $run"
echo "==> running on $dest: $run"
ssh_run -t "$dest" "$run"
