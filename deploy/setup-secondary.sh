#!/usr/bin/env bash
# Set up a fresh Debian 12/13 VPS as a secondary name server for the Yomi
# Connect zone (yomi.direct). Run as root:
#
#     bash setup-secondary.sh [--config secondary.env] [--yes]
#     bash setup-secondary.sh --check [--config secondary.env]
#
# NSD (Debian's package) transfers the zone from the primary (the VPS set up
# by setup-vps.sh) with the TSIG key, follows its NOTIFYs and answers for the
# zone on this server's public addresses. Nothing else listens: ufw allows
# SSH and 53 only, with the same per-source DNS rate limit as the primary (the
# primary is exempt).
#
# The admin user, unattended-upgrades, fail2ban, ufw, sshd hardening and
# journald retention are setup-vps.sh's own steps (this script sources it).
# Idempotent: safe to re-run after changing secondary.env.
#
# --yes skips the "test your admin login first" prompt before sshd is hardened.
# YOMI_SETUP_NO_SYSTEMD=1 (container tests only) skips systemctl, ufw and
# reloading sshd.
set -euo pipefail

SECONDARY_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=deploy/setup-vps.sh
source "$SECONDARY_DIR/setup-vps.sh"

SETUP_SCRIPT=setup-secondary.sh
RERUN_COMMAND="deploy/remote-setup.sh --secondary"
NSD_CONF=/etc/nsd/nsd.conf.d/yomi.conf
NSD_MAIN_CONF=/etc/nsd/nsd.conf

# ---------------------------------------------------------------------------
# Configuration (overrides setup-vps.sh's functions of the same name)

apply_defaults() {
	: "${ADMIN_USER:=}" "${ADMIN_SSH_KEY:=}" "${ADMIN_SUDO:=nopasswd}"
	: "${VPS_IPV4:=}" "${VPS_IPV6:=}"
	: "${ZONE:=yomi.direct}" "${NS_HOST:=ns2.yomi.watch}"
	: "${PRIMARY_IPS:=}"
	: "${TSIG_KEY_NAME:=yomi-axfr}" "${TSIG_ALGORITHM:=hmac-sha256}" "${TSIG_SECRET:=}"
	: "${DNS_RATELIMIT_QPS:=50}"
	# An hour after the primary's default (04:30), so both are never down at
	# the same time; an explicit value (empty: never) always wins.
	[[ -n ${AUTO_REBOOT_TIME+set} ]] || AUTO_REBOOT_TIME=05:30
	ZONE=${ZONE%.}
	NS_HOST=${NS_HOST%.}
	# setup-vps.sh's shared steps read these; a secondary has neither.
	DEPLOY_KEYS=()
	BACKUP_AGE_RECIPIENTS=""
	return 0
}

# lower <text>: in lowercase (bash 3.2 on macOS, where --check may run, has no ${x,,}).
lower() { tr '[:upper:]' '[:lower:]' <<<"$1"; }

# Checks every setting and reports all problems at once.
validate_config() {
	local errors=() x
	apply_defaults

	if [[ ! $ADMIN_USER =~ ^[a-z_][a-z0-9_-]{0,31}$ ]]; then
		errors+=("ADMIN_USER must be a lowercase user name (got '$ADMIN_USER')")
	elif [[ $ADMIN_USER == root || $ADMIN_USER == nsd ]]; then
		errors+=("ADMIN_USER cannot be '$ADMIN_USER' (reserved)")
	fi
	is_ssh_pubkey "$ADMIN_SSH_KEY" || errors+=("ADMIN_SSH_KEY must be one OpenSSH public key line (e.g. the contents of ~/.ssh/id_ed25519.pub)")
	[[ $ADMIN_SUDO == nopasswd || $ADMIN_SUDO == password ]] || errors+=("ADMIN_SUDO must be 'nopasswd' or 'password'")

	if ! is_ipv4 "$VPS_IPV4"; then
		errors+=("VPS_IPV4 must be an IPv4 address (got '$VPS_IPV4')")
	elif is_private_ipv4 "$VPS_IPV4"; then
		errors+=("VPS_IPV4 must be a public address (got private '$VPS_IPV4')")
	fi
	[[ -z $VPS_IPV6 ]] || is_ipv6 "$VPS_IPV6" || errors+=("VPS_IPV6 must be an IPv6 address or empty (got '$VPS_IPV6')")

	for x in ZONE NS_HOST; do
		is_hostname "${!x}" || errors+=("$x must be a lowercase DNS name (got '${!x}')")
	done
	[[ $NS_HOST != *".$ZONE" && $NS_HOST != "$ZONE" ]] || errors+=("NS_HOST must be outside ZONE (its address lives at the registrar)")

	[[ -n $PRIMARY_IPS ]] || errors+=("PRIMARY_IPS is required: the primary's address(es), VPS_IPV4 (and VPS_IPV6) in its vps.env")
	for x in $PRIMARY_IPS; do
		if ! is_ip "$x"; then
			errors+=("PRIMARY_IPS: '$x' is not an IP address")
		elif [[ $x == "$VPS_IPV4" || $(lower "$x") == $(lower "$VPS_IPV6") ]]; then
			errors+=("PRIMARY_IPS: '$x' is this server's own address")
		fi
	done

	[[ $TSIG_KEY_NAME =~ ^[a-z0-9]([a-z0-9.-]{0,61}[a-z0-9])?$ ]] || errors+=("TSIG_KEY_NAME must be a simple lowercase name (got '$TSIG_KEY_NAME')")
	[[ $TSIG_ALGORITHM =~ ^hmac-sha(256|384|512)$ ]] || errors+=("TSIG_ALGORITHM must be hmac-sha256, hmac-sha384 or hmac-sha512")
	if [[ -z $TSIG_SECRET ]]; then
		errors+=("TSIG_SECRET is required: the primary's key (shown at the end of setup-vps.sh, or: sudo grep TSIG_SECRET /etc/yomi-connect/secrets on the primary)")
	elif [[ ! $TSIG_SECRET =~ ^[A-Za-z0-9+/]{16,}={0,2}$ ]]; then
		errors+=("TSIG_SECRET must be base64 (at least 16 characters)")
	fi

	[[ $DNS_RATELIMIT_QPS =~ ^[0-9]{1,5}$ ]] || errors+=("DNS_RATELIMIT_QPS must be a number of queries per second per source (0: no limit)")
	[[ -z $AUTO_REBOOT_TIME || $AUTO_REBOOT_TIME =~ ^([01][0-9]|2[0-3]):[0-5][0-9]$ ]] || errors+=("AUTO_REBOOT_TIME must be HH:MM or empty")

	if ((${#errors[@]})); then
		printf 'ERROR: invalid configuration:\n' >&2
		printf '  - %s\n' "${errors[@]}" >&2
		return 1
	fi
	if [[ $DNS_RATELIMIT_QPS == 0 ]]; then
		warn "DNS_RATELIMIT_QPS=0: no per-source rate limit on port 53"
	fi
	if [[ $AUTO_REBOOT_TIME == 04:30 ]]; then
		warn "AUTO_REBOOT_TIME=04:30 is the primary's default: if the primary reboots then too, the zone is offline for a few minutes"
	fi
}

load_config() {
	local file=$1 mode
	[[ -f $file ]] || die "config file $file not found (copy secondary.env.example to secondary.env and fill it in)"
	# secondary.env holds TSIG_SECRET: keep it private.
	mode=$(file_mode "$file")
	if [[ $mode =~ ^[0-7]+$ ]] && ((8#$mode & 8#077)); then
		warn "$file is readable or writable by group/others (mode $mode); changing it to 600"
		chmod 600 "$file" || warn "could not chmod 600 $file; fix its permissions yourself"
	fi
	# shellcheck disable=SC1090
	source "$file"
	validate_config || exit 1
}

# The template variables below are read by setup-vps.sh's steps.
# shellcheck disable=SC2034
derive_values() {
	SSH_ALLOW_USERS=$ADMIN_USER
	if [[ -n $AUTO_REBOOT_TIME ]]; then
		AUTO_REBOOT=true
	else
		AUTO_REBOOT=false
		AUTO_REBOOT_TIME=05:30
	fi
}

# The primary sends NOTIFYs and serves the transfers: exempt from the limit.
dns_ratelimit_exempt() {
	# shellcheck disable=SC2086 # one address per line
	printf '%s\n' $PRIMARY_IPS
}

firewall_rules() { printf '%s\n' '53 DNS (NSD, secondary)'; }

# NSD's part of the configuration (/etc/nsd/nsd.conf includes nsd.conf.d).
# Transfers always need the TSIG key. NOTIFY is only accepted from the
# primary's addresses, signed or not (it only makes NSD ask the primary for
# the SOA, over a signed transfer). No transfers are served from here.
render_nsd_conf() {
	local ip
	cat <<EOF
# Managed by yomi-connect setup-secondary.sh; changes are overwritten on re-run.
# Secondary for $ZONE: the zone comes from the primary ($PRIMARY_IPS) over
# TSIG-signed transfers; only this server's public addresses answer.
server:
	ip-address: $VPS_IPV4
EOF
	[[ -z $VPS_IPV6 ]] || printf '\tip-address: %s\n' "$VPS_IPV6"
	cat <<EOF
	hide-version: yes
	hide-identity: yes
	refuse-any: yes
	zonesdir: "/var/lib/nsd"
	# Keep the transferred zone on disk, so a restart answers at once.
	zonefiles-write: 3600

key:
	name: "$TSIG_KEY_NAME"
	algorithm: $TSIG_ALGORITHM
	secret: "$TSIG_SECRET"

zone:
	name: "$ZONE"
	zonefile: "$ZONE.zone"
	# Transfers leave from the public addresses the primary knows.
	outgoing-interface: $VPS_IPV4
EOF
	[[ -z $VPS_IPV6 ]] || printf '\toutgoing-interface: %s\n' "$VPS_IPV6"
	for ip in $PRIMARY_IPS; do
		printf '\tallow-notify: %s NOKEY\n' "$ip"
		printf '\tallow-notify: %s %s\n' "$ip" "$TSIG_KEY_NAME"
	done
	for ip in $PRIMARY_IPS; do
		printf '\trequest-xfr: AXFR %s %s\n' "$ip" "$TSIG_KEY_NAME"
	done
}

# ---------------------------------------------------------------------------
# Steps

install_packages() {
	step "Installing packages"
	export DEBIAN_FRONTEND=noninteractive
	apt-get update -q
	local base=(ca-certificates sudo openssh-server ufw fail2ban python3-systemd
		unattended-upgrades bind9-dnsutils nftables iptables procps nsd)
	if ! dpkg-query -W -f '${Status}' chrony ntpsec systemd-timesyncd 2>/dev/null | grep -q 'install ok installed'; then
		# TSIG signatures are only valid within 300 s of the primary's clock.
		base+=(systemd-timesyncd)
	fi
	apt_install "${base[@]}"
	info "nsd $(dpkg-query -W -f '${Version}' nsd)"
}

# serial_at <address>: the zone's SOA serial there, or nothing.
serial_at() { dig +short +norecurse +time=2 +tries=1 @"$1" "$ZONE" SOA 2>/dev/null | awk '{print $3}'; }

setup_nsd() {
	step "NSD (secondary for $ZONE)"
	grep -Eq '^[[:space:]]*include:[[:space:]]*"?/etc/nsd/nsd\.conf\.d/\*\.conf' "$NSD_MAIN_CONF" ||
		die "$NSD_MAIN_CONF does not include /etc/nsd/nsd.conf.d/*.conf (Debian's default does); add 'include: \"/etc/nsd/nsd.conf.d/*.conf\"' and re-run"
	local rendered backup="" changed
	rendered=$(render_nsd_conf)
	if [[ -f $NSD_CONF ]]; then
		backup=$(mktemp)
		cp -p "$NSD_CONF" "$backup"
	fi
	# Holds the TSIG secret: readable by root and the nsd group only.
	write_file "$NSD_CONF" 0640 root:nsd <<<"$rendered"
	changed=$WROTE
	if ! nsd-checkconf "$NSD_MAIN_CONF"; then
		if [[ -n $backup ]]; then mv -f "$backup" "$NSD_CONF"; else rm -f "$NSD_CONF"; fi
		die "nsd-checkconf rejected the configuration; restored the previous state, NSD was not restarted"
	fi
	[[ -z $backup ]] || rm -f "$backup"
	svc enable nsd
	if ((changed)); then svc restart nsd; else svc start nsd; fi
	[[ $NO_SYSTEMD != 1 ]] || return 0

	local serial="" i
	for ((i = 0; i < 30; i++)); do
		serial=$(serial_at "$VPS_IPV4")
		[[ -z $serial ]] || break
		sleep 1
	done
	if [[ -n $serial ]]; then
		info "NSD answers for $ZONE on $VPS_IPV4 (serial $serial)"
	else
		warn "NSD does not answer for $ZONE yet. On the primary, $VPS_IPV4 must be in SECONDARY_AXFR_IPS (re-run setup-vps.sh there) and TSIG_SECRET must be the same; see journalctl -u nsd"
	fi
}

# ---------------------------------------------------------------------------
# Summary

print_summary() {
	local first_primary=${PRIMARY_IPS%% *}
	cat <<EOF

==============================================================================
 Setup finished: secondary name server for $ZONE.
==============================================================================

1. DNS at the registrar, in the zone of $NS_HOST (e.g. yomi.watch):

EOF
	record "$NS_HOST." A "$VPS_IPV4"
	[[ -z $VPS_IPV6 ]] || record "$NS_HOST." AAAA "$VPS_IPV6"
	cat <<EOF

2. On the primary, in vps.env, then re-run setup-vps.sh there:
    SECONDARY_NS        add $NS_HOST
    SECONDARY_AXFR_IPS  add $VPS_IPV4${VPS_IPV6:+ $VPS_IPV6}
    (TSIG_KEY_NAME, TSIG_ALGORITHM and TSIG_SECRET as here)

3. At the registrar of $ZONE: add $NS_HOST to its name servers.

4. Verify (the serials must match):
    dig +norecurse @$first_primary $ZONE SOA
    dig +norecurse @$VPS_IPV4 $ZONE SOA
    dig +trace $ZONE NS                         # after the registrar change
EOF
	print_ssh_status
}


# ---------------------------------------------------------------------------

usage() {
	cat <<'EOF'
usage: setup-secondary.sh [--config FILE] [--yes]
       setup-secondary.sh --check [--config FILE]
  --config FILE  configuration (default: secondary.env next to this script)
  --yes          do not ask to confirm the admin login before hardening sshd
  --check        only validate the configuration
EOF
}

main() {
	local config="$SECONDARY_DIR/secondary.env" check=0
	while (($#)); do
		case "$1" in
		--config)
			[[ $# -ge 2 ]] || { usage >&2; exit 2; }
			config=$2
			shift 2
			;;
		--yes) ASSUME_YES=1; shift ;;
		--check) check=1; shift ;;
		-h | --help) usage; exit 0 ;;
		*) usage >&2; exit 2 ;;
		esac
	done

	load_config "$config"
	if ((check)); then
		echo "configuration OK: $config"
		exit 0
	fi
	preflight
	umask 022
	install_packages
	derive_values
	setup_admin
	setup_unattended_upgrades
	setup_fail2ban
	setup_firewall
	harden_ssh
	setup_nsd
	setup_journald
	print_summary
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
	main "$@"
fi
