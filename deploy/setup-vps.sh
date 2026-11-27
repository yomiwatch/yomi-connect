#!/usr/bin/env bash
# Set up a fresh Debian 12/13 VPS for Yomi Connect. Run as root:
#
#     bash setup-vps.sh [--config vps.env] [--yes]
#     bash setup-vps.sh --check [--config vps.env]   # validate vps.env only
#
# Idempotent: safe to re-run after changing vps.env. Generated secrets are
# kept in /etc/yomi-connect/secrets (root only) and reused.
#
# What it does: admin user (sudo, SSH key), unattended-upgrades, fail2ban,
# ufw, sshd hardening (keys only, no root login) after checking that the
# admin can log in, PowerDNS Authoritative (repo.powerdns.com, SQLite, API on
# localhost, AXFR/NOTIFY with TSIG to the secondaries, the zone), Caddy
# (Caddy's repo, TLS + reverse proxy; optionally the static TV app at
# TV_APP_HOST), the yomi-connect service user, env
# file, systemd unit, activate/backup/watchdog scripts and timers, a
# restricted `deploy` user for GitHub Actions and, with TV_APP_HOST, a
# restricted `deploy-tv` user for the TV app's releases (yomi-tv-activate,
# signed releases only). At the end it prints the DNS
# records for the registrar, the GitHub settings and a verification checklist.
#
# --yes skips the "test your admin login first" prompt before sshd is hardened.
# YOMI_SETUP_NO_SYSTEMD=1 (container tests only) skips systemctl, ufw and
# reloading sshd.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
FILES="$SCRIPT_DIR/files"

CADDY_KEY_URL="https://dl.cloudsmith.io/public/caddy/stable/gpg.key"
CADDY_KEY_FPR="65760C51EDEA2017CEA2CA15155B6D79CA56EA34"
PDNS_KEY_URL="https://repo.powerdns.com/FD380FBB-pub.asc"
PDNS_KEY_FPR="9FAAA5577E8FCF62093D036C1B0C6205FD380FBB"
PDNS_MIN_VERSION="4.9"

ETC_DIR=/etc/yomi-connect
SECRETS_FILE=$ETC_DIR/secrets
APP_DIR=/opt/yomi-connect
PDNS_DB=/var/lib/powerdns/pdns.sqlite3
PDNS_SCHEMA=/usr/share/pdns-backend-sqlite3/schema/schema.sqlite3.sql
SSHD_DROPIN=/etc/ssh/sshd_config.d/10-yomi-hardening.conf
DEPLOY_USER=deploy
RELEASE_SIGNERS_FILE=$ETC_DIR/release-signers
BACKUP_RECIPIENTS_FILE=$ETC_DIR/backup-recipients
SIGNING_NAMESPACE=yomi-connect-release
CADDY_ADMIN_SOCKET=/run/caddy/admin.sock
CADDY_DROPIN=/etc/systemd/system/caddy.service.d/10-yomi-admin-socket.conf
# The TV app's releases (installed by yomi-tv-activate), served by Caddy at
# TV_APP_HOST. A separate deploy user and signers file: a yomi-tv deploy key
# cannot activate Connect and a Connect key cannot activate the TV app.
TV_APP_ROOT=/var/www/yomi-tv
TV_DEPLOY_USER=deploy-tv
TV_RELEASE_SIGNERS_FILE=$ETC_DIR/tv-release-signers
TV_SIGNING_NAMESPACE=yomi-tv-release
TV_APP_CONF=$ETC_DIR/tv-app.conf
TV_DEPLOY_SUDOERS=/etc/sudoers.d/yomi-tv-deploy
JOURNALD_DROPIN=/etc/systemd/journald.conf.d/50-yomi-retention.conf
UFW_BEGIN="# BEGIN yomi-connect DNS rate limit (managed by setup-vps.sh)"
UFW_END="# END yomi-connect DNS rate limit"
# The setup always configures PowerDNS on this VPS; yomi-connect then only
# talks to 127.0.0.1, which lets its unit deny all other IP traffic.
DNS_PROVIDER=powerdns
LISTEN_PORT=8080

NO_SYSTEMD="${YOMI_SETUP_NO_SYSTEMD:-0}"
# The script the messages tell to re-run, and the command for that from a
# checkout (setup-secondary.sh sets its own).
SETUP_SCRIPT=setup-vps.sh
RERUN_COMMAND=deploy/remote-setup.sh
ASSUME_YES=0
WROTE=0
SSH_HARDENED=0
GENERATED_TSIG=0
ENV_CHANGED=0
SSH_PORTS=22
DEPLOY_KEYS=()
SIGNING_KEYS=()
TV_DEPLOY_KEYS=()
TV_SIGNING_KEYS=()

# ---------------------------------------------------------------------------
# Output helpers

step() { printf '\n==> %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }
warn() { printf 'WARNING: %s\n' "$*" >&2; }
die() {
	printf 'ERROR: %s\n' "$*" >&2
	exit 1
}

svc() {
	if [[ $NO_SYSTEMD == 1 ]]; then
		info "(test mode, skipped) systemctl $*"
		return 0
	fi
	systemctl "$@"
}

# write_file <dest> <mode> <owner:group> < content
# Writes only when the content differs; sets WROTE=1 when it changed the file.
write_file() {
	local dest=$1 mode=$2 owner=$3 tmp
	tmp=$(mktemp)
	cat >"$tmp"
	WROTE=0
	if [[ -f $dest ]] && cmp -s "$tmp" "$dest"; then
		rm -f "$tmp"
		chmod "$mode" "$dest"
		chown "$owner" "$dest"
		return 0
	fi
	install -D -m "$mode" -o "${owner%%:*}" -g "${owner##*:}" "$tmp" "$dest"
	rm -f "$tmp"
	WROTE=1
	info "wrote $dest"
}

# write_rendered <render function> <dest> <mode> <owner:group>
# Renders first (so a rendering error stops the script), then writes.
# Never pipe into write_file: the pipe runs it in a subshell and WROTE is lost.
write_rendered() {
	local fn=$1 content
	shift
	content=$("$fn")
	write_file "$@" <<<"$content"
}

# render_template <file> <VAR>... : replaces @VAR@ with the value of $VAR.
render_template() {
	local file=$1 content name
	shift
	content=$(<"$file")
	for name in "$@"; do
		content=${content//"@$name@"/"${!name}"}
	done
	if [[ $content =~ @[A-Z][A-Z0-9_]*@ ]]; then
		die "template $file: placeholder ${BASH_REMATCH[0]} has no value"
	fi
	printf '%s\n' "$content"
}

# ---------------------------------------------------------------------------
# Validation

is_ipv4() {
	local ip=$1 part
	[[ $ip =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ ]] || return 1
	local IFS=.
	for part in $ip; do
		((10#$part <= 255)) || return 1
	done
}

is_ipv6() {
	[[ $1 =~ ^[0-9A-Fa-f:]+$ && $1 == *:*:* && ${#1} -le 39 ]]
}

is_ip() { is_ipv4 "$1" || is_ipv6 "$1"; }

is_cidr() {
	local ip=${1%/*} len=${1#*/}
	[[ $1 == */* ]] || return 1
	[[ $len =~ ^[0-9]{1,3}$ ]] || return 1
	if is_ipv4 "$ip"; then
		((len <= 32))
	else
		is_ipv6 "$ip" && ((len <= 128))
	fi
}

is_hostname() {
	local h=$1
	((${#h} <= 253)) || return 1
	[[ $h =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$ ]]
}

is_private_ipv4() {
	[[ $1 =~ ^(10\.|127\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.|169\.254\.|100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.) ]]
}

EMAIL_RE='^[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+\.)+[A-Za-z]{2,63}$'
SSH_KEY_RE='^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com) [A-Za-z0-9+/]+={0,3}( [^[:cntrl:]]*)?$'

is_ssh_pubkey() {
	[[ $1 =~ $SSH_KEY_RE ]] || return 1
	if command -v ssh-keygen >/dev/null 2>&1; then
		local tmp rc=0
		tmp=$(mktemp)
		printf '%s\n' "$1" >"$tmp"
		ssh-keygen -l -f "$tmp" >/dev/null 2>&1 || rc=1
		rm -f "$tmp"
		return "$rc"
	fi
}

# key_material "<type> <base64> [comment]" -> "<type> <base64>"
key_material() {
	local type blob rest
	read -r type blob rest <<<"$1"
	printf '%s %s' "$type" "$blob"
}

# key_lines <value>: one key per line, leading/trailing blanks and empty
# lines removed (lists of SSH keys are newline-separated: keys contain spaces).
key_lines() {
	local line
	while IFS= read -r line; do
		line=${line#"${line%%[![:space:]]*}"}
		line=${line%"${line##*[![:space:]]}"}
		[[ -n $line ]] && printf '%s\n' "$line"
	done <<<"$1"
}

# signer_principal <key line> <index>: the key's comment when it is a simple
# name, else signer-<index>.
signer_principal() {
	local type blob comment
	read -r type blob comment <<<"$1"
	if [[ $comment =~ ^[A-Za-z0-9._@+-]{1,64}$ ]]; then
		printf '%s' "$comment"
	else
		printf 'signer-%s' "$2"
	fi
}

AGE_RECIPIENT_RE='^age1[02-9ac-hj-np-z]{58}$'

apply_defaults() {
	: "${ADMIN_USER:=}" "${ADMIN_SSH_KEY:=}" "${DEPLOY_SSH_KEY:=}" "${DEPLOY_PUBKEYS:=}"
	: "${RELEASE_SIGNING_PUBKEYS:=}" "${BACKUP_AGE_RECIPIENTS:=}"
	: "${TV_DEPLOY_PUBKEYS:=}" "${TV_RELEASE_SIGNING_PUBKEYS:=}"
	: "${DNS_RATELIMIT_QPS:=50}"
	: "${VPS_IPV4:=}" "${VPS_IPV6:=}" "${ACME_EMAIL:=}" "${PSL_TXT:=}" "${TMDB_KEY:=}"
	: "${ADMIN_SUDO:=nopasswd}"
	: "${API_HOST:=connect.yomi.watch}" "${TV_APP_HOST:=}"
	: "${ZONE:=yomi.direct}"
	: "${NS_HOST:=ns1.yomi.watch}"
	: "${HOSTMASTER_EMAIL:=hostmaster@yomi.watch}"
	: "${SECONDARY_NS:=}" "${SECONDARY_AXFR_IPS:=}" "${SECONDARY_NOTIFY_IPS:=}"
	: "${TSIG_KEY_NAME:=yomi-axfr}" "${TSIG_ALGORITHM:=hmac-sha256}" "${TSIG_SECRET:=}"
	: "${PDNS_SERIES:=49}"
	: "${BACKUP_DIR:=/var/backups/yomi-connect}" "${BACKUP_KEEP_DAYS:=14}"
	: "${AXFR_ALLOW_UNSIGNED_IPS:=}"
	# Automatic reboots take this name server down for a few minutes; that is
	# only harmless when a secondary keeps answering. So the default is 04:30
	# with a secondary and "never" without one; an explicit value always wins.
	if [[ -z ${AUTO_REBOOT_TIME+set} ]]; then
		if [[ -n $SECONDARY_NS ]]; then AUTO_REBOOT_TIME=04:30; else AUTO_REBOOT_TIME=; fi
	fi
	# DEPLOY_SSH_KEY (one key, older configs) and DEPLOY_PUBKEYS (one per line)
	# both feed the deploy user's authorized_keys.
	local k
	DEPLOY_KEYS=()
	while IFS= read -r k; do DEPLOY_KEYS+=("$k"); done < <(key_lines "$DEPLOY_SSH_KEY"$'\n'"$DEPLOY_PUBKEYS")
	SIGNING_KEYS=()
	while IFS= read -r k; do SIGNING_KEYS+=("$k"); done < <(key_lines "$RELEASE_SIGNING_PUBKEYS")
	TV_DEPLOY_KEYS=()
	while IFS= read -r k; do TV_DEPLOY_KEYS+=("$k"); done < <(key_lines "$TV_DEPLOY_PUBKEYS")
	TV_SIGNING_KEYS=()
	while IFS= read -r k; do TV_SIGNING_KEYS+=("$k"); done < <(key_lines "$TV_RELEASE_SIGNING_PUBKEYS")
	ZONE=${ZONE%.}
	NS_HOST=${NS_HOST%.}
	API_HOST=${API_HOST%.}
	TV_APP_HOST=${TV_APP_HOST%.}
	if [[ -z $SECONDARY_NOTIFY_IPS ]]; then
		local a
		for a in $SECONDARY_AXFR_IPS; do
			is_ip "$a" && SECONDARY_NOTIFY_IPS+="${SECONDARY_NOTIFY_IPS:+ }$a"
		done
	fi
	return 0
}

# Checks every setting and reports all problems at once.
validate_config() {
	local errors=() x k
	apply_defaults

	if [[ ! $ADMIN_USER =~ ^[a-z_][a-z0-9_-]{0,31}$ ]]; then
		errors+=("ADMIN_USER must be a lowercase user name (got '$ADMIN_USER')")
	elif [[ $ADMIN_USER == root || $ADMIN_USER == "$DEPLOY_USER" || $ADMIN_USER == "$TV_DEPLOY_USER" || $ADMIN_USER == yomi-connect || $ADMIN_USER == pdns || $ADMIN_USER == caddy ]]; then
		errors+=("ADMIN_USER cannot be '$ADMIN_USER' (reserved)")
	fi
	is_ssh_pubkey "$ADMIN_SSH_KEY" || errors+=("ADMIN_SSH_KEY must be one OpenSSH public key line (e.g. the contents of ~/.ssh/id_ed25519.pub)")
	[[ $ADMIN_SUDO == nopasswd || $ADMIN_SUDO == password ]] || errors+=("ADMIN_SUDO must be 'nopasswd' or 'password'")
	local admin_material="" seen=" " material i
	[[ -z $ADMIN_SSH_KEY ]] || admin_material=$(key_material "$ADMIN_SSH_KEY")
	if [[ $DEPLOY_SSH_KEY == *$'\n'* ]]; then
		errors+=("DEPLOY_SSH_KEY holds one key; put several in DEPLOY_PUBKEYS (one per line)")
	fi
	for k in "${DEPLOY_KEYS[@]}"; do
		if ! is_ssh_pubkey "$k"; then
			errors+=("DEPLOY_SSH_KEY/DEPLOY_PUBKEYS: '${k:0:40}...' is not an OpenSSH public key line (one per line, without options)")
			continue
		fi
		material=$(key_material "$k")
		if [[ $material == "$admin_material" ]]; then
			errors+=("DEPLOY_SSH_KEY/DEPLOY_PUBKEYS must be separate keys, not ADMIN_SSH_KEY")
		elif [[ $seen == *" ${material#* } "* ]]; then
			errors+=("DEPLOY_SSH_KEY/DEPLOY_PUBKEYS: the key '${k:0:40}...' is listed twice")
		fi
		seen+="${material#* } "
	done
	if ((${#SIGNING_KEYS[@]} == 0)); then
		errors+=("RELEASE_SIGNING_PUBKEYS is required: the public key(s) allowed to sign releases (one per line); without it every deploy is refused (see vps.env.example)")
	fi
	local principals=" " principal
	i=0
	for k in "${SIGNING_KEYS[@]}"; do
		i=$((i + 1))
		if ! is_ssh_pubkey "$k"; then
			errors+=("RELEASE_SIGNING_PUBKEYS: '${k:0:40}...' is not an OpenSSH public key line (one per line)")
			continue
		fi
		material=$(key_material "$k")
		if [[ $material == "$admin_material" ]]; then
			errors+=("RELEASE_SIGNING_PUBKEYS must not contain ADMIN_SSH_KEY: use a separate signing key")
		elif [[ $seen == *" ${material#* } "* ]]; then
			errors+=("RELEASE_SIGNING_PUBKEYS: '${k:0:40}...' is also a deploy key or listed twice; signing keys must be separate keys")
		fi
		seen+="${material#* } "
		principal=$(signer_principal "$k" "$i")
		if [[ $principals == *" $principal "* ]]; then
			errors+=("RELEASE_SIGNING_PUBKEYS: two keys have the comment '$principal'; give each key its own comment (it names the signer in the logs)")
		fi
		principals+="$principal "
	done
	for x in $BACKUP_AGE_RECIPIENTS; do
		[[ $x =~ $AGE_RECIPIENT_RE ]] || errors+=("BACKUP_AGE_RECIPIENTS: '$x' is not an age public key (age1..., from age-keygen)")
	done
	[[ $DNS_RATELIMIT_QPS =~ ^[0-9]{1,5}$ ]] || errors+=("DNS_RATELIMIT_QPS must be a number of queries per second per source (0: no limit)")

	if ! is_ipv4 "$VPS_IPV4"; then
		errors+=("VPS_IPV4 must be an IPv4 address (got '$VPS_IPV4')")
	elif is_private_ipv4 "$VPS_IPV4"; then
		errors+=("VPS_IPV4 must be a public address (got private '$VPS_IPV4')")
	fi
	[[ -z $VPS_IPV6 ]] || is_ipv6 "$VPS_IPV6" || errors+=("VPS_IPV6 must be an IPv6 address or empty (got '$VPS_IPV6')")

	for x in API_HOST ZONE NS_HOST; do
		is_hostname "${!x}" || errors+=("$x must be a lowercase DNS name (got '${!x}')")
	done
	[[ $NS_HOST != *".$ZONE" ]] || errors+=("NS_HOST must be outside ZONE (its address lives at the registrar)")
	[[ $API_HOST != *".$ZONE" && $API_HOST != "$ZONE" ]] || errors+=("API_HOST must be outside ZONE")
	if [[ -n $TV_APP_HOST ]]; then
		if ! is_hostname "$TV_APP_HOST"; then
			errors+=("TV_APP_HOST must be a lowercase DNS name or empty (got '$TV_APP_HOST')")
		elif [[ $TV_APP_HOST == "$API_HOST" || $TV_APP_HOST == "$NS_HOST" ]]; then
			errors+=("TV_APP_HOST must differ from API_HOST and NS_HOST")
		elif [[ $TV_APP_HOST == *".$ZONE" || $TV_APP_HOST == "$ZONE" ]]; then
			errors+=("TV_APP_HOST must be outside ZONE")
		fi
		validate_tv_keys
	fi
	if [[ ! $HOSTMASTER_EMAIL =~ ^[a-z0-9_+-]+@([a-z0-9-]+\.)+[a-z]{2,63}$ ]]; then
		errors+=("HOSTMASTER_EMAIL must be an address like hostmaster@yomi.watch (no dots before the @)")
	fi
	[[ -z $ACME_EMAIL || $ACME_EMAIL =~ $EMAIL_RE ]] || errors+=("ACME_EMAIL must be an email address or empty")

	for x in $SECONDARY_NS; do
		is_hostname "${x%.}" || errors+=("SECONDARY_NS: '$x' is not a DNS name")
	done
	for x in $SECONDARY_AXFR_IPS; do
		is_ip "$x" || is_cidr "$x" || errors+=("SECONDARY_AXFR_IPS: '$x' is not an IP address or CIDR")
	done
	for x in $SECONDARY_NOTIFY_IPS; do
		is_ip "$x" || errors+=("SECONDARY_NOTIFY_IPS: '$x' is not an IP address")
	done
	for x in $AXFR_ALLOW_UNSIGNED_IPS; do
		is_ip "$x" || is_cidr "$x" || errors+=("AXFR_ALLOW_UNSIGNED_IPS: '$x' is not an IP address or CIDR")
	done
	if [[ -n $SECONDARY_NS && -z $SECONDARY_AXFR_IPS ]]; then
		errors+=("SECONDARY_NS is set but SECONDARY_AXFR_IPS is empty: the secondaries could not transfer the zone")
	fi
	if [[ -n $SECONDARY_AXFR_IPS ]]; then
		[[ $TSIG_KEY_NAME =~ ^[a-z0-9]([a-z0-9.-]{0,61}[a-z0-9])?$ ]] || errors+=("TSIG_KEY_NAME must be a simple lowercase name (got '$TSIG_KEY_NAME')")
		[[ $TSIG_ALGORITHM =~ ^hmac-sha(256|384|512)$ ]] || errors+=("TSIG_ALGORITHM must be hmac-sha256, hmac-sha384 or hmac-sha512")
		[[ -z $TSIG_SECRET || $TSIG_SECRET =~ ^[A-Za-z0-9+/]{16,}={0,2}$ ]] || errors+=("TSIG_SECRET must be base64 (at least 16 characters) or empty")
	fi

	[[ ${#PSL_TXT} -le 255 && $PSL_TXT != *[\"\\]* && $PSL_TXT != *[[:cntrl:]]* ]] || errors+=("PSL_TXT must be at most 255 characters without quotes or backslashes")
	[[ $TMDB_KEY =~ ^[A-Za-z0-9._-]*$ ]] || errors+=("TMDB_KEY contains unexpected characters")
	[[ $PDNS_SERIES =~ ^[0-9]{2}$ ]] && ((PDNS_SERIES >= 49)) || errors+=("PDNS_SERIES must be 49 or newer (e.g. 49 for PowerDNS Authoritative 4.9)")
	[[ $BACKUP_DIR =~ ^/[A-Za-z0-9._/-]+$ && $BACKUP_DIR != *..* ]] || errors+=("BACKUP_DIR must be an absolute path")
	[[ $BACKUP_KEEP_DAYS =~ ^[0-9]{1,3}$ ]] && ((BACKUP_KEEP_DAYS >= 1)) || errors+=("BACKUP_KEEP_DAYS must be a number between 1 and 999")
	[[ -z $AUTO_REBOOT_TIME || $AUTO_REBOOT_TIME =~ ^([01][0-9]|2[0-3]):[0-5][0-9]$ ]] || errors+=("AUTO_REBOOT_TIME must be HH:MM or empty")

	if ((${#errors[@]})); then
		printf 'ERROR: invalid configuration:\n' >&2
		printf '  - %s\n' "${errors[@]}" >&2
		return 1
	fi
	if [[ -z $SECONDARY_NS ]]; then
		warn "no SECONDARY_NS configured: $ZONE will have a single name server (works, but add a secondary for redundancy)"
	fi
	if ((${#DEPLOY_KEYS[@]} == 0)); then
		warn "DEPLOY_SSH_KEY and DEPLOY_PUBKEYS are empty: no deploy user, so GitHub Actions cannot deploy yet"
	fi
	if [[ -z $BACKUP_AGE_RECIPIENTS ]]; then
		warn_backup_encryption
	fi
	if [[ -z $TV_APP_HOST ]] && ((${#TV_DEPLOY_KEYS[@]} + ${#TV_SIGNING_KEYS[@]})); then
		warn "TV_DEPLOY_PUBKEYS/TV_RELEASE_SIGNING_PUBKEYS are ignored: TV_APP_HOST is empty"
	fi
	if [[ $DNS_RATELIMIT_QPS == 0 ]]; then
		warn "DNS_RATELIMIT_QPS=0: no per-source rate limit on port 53"
	fi
	if [[ -n $AXFR_ALLOW_UNSIGNED_IPS ]]; then
		warn "AXFR_ALLOW_UNSIGNED_IPS lets $AXFR_ALLOW_UNSIGNED_IPS transfer the zone without TSIG; use it only for a secondary that cannot do TSIG"
	fi
	if [[ -n $AUTO_REBOOT_TIME && -z $SECONDARY_NS ]]; then
		warn "AUTO_REBOOT_TIME=$AUTO_REBOOT_TIME without a secondary: every reboot takes DNS for all servers offline for a few minutes"
	fi
}

# The TV app's keys (only with TV_APP_HOST); appends to validate_config's
# errors array. TV deploy keys are separate from every other key, so a
# yomi-tv deploy key cannot log in as `deploy` and vice versa. TV signing
# keys may be the same as RELEASE_SIGNING_PUBKEYS (the namespaces differ, so
# a signature for one never validates the other), but not a login key.
validate_tv_keys() {
	local admin_material="" logins=" " tv_logins=" " signers=" " principals=" " principal material k i=0
	[[ -z $ADMIN_SSH_KEY ]] || admin_material=$(key_material "$ADMIN_SSH_KEY")
	for k in "${DEPLOY_KEYS[@]}"; do logins+="$(key_material "$k" | cut -d' ' -f2) "; done
	if ((${#TV_DEPLOY_KEYS[@]} == 0)); then
		errors+=("TV_DEPLOY_PUBKEYS is required with TV_APP_HOST: the public key(s) that may deploy TV app releases (one per line; see vps.env.example)")
	fi
	for k in "${TV_DEPLOY_KEYS[@]}"; do
		if ! is_ssh_pubkey "$k"; then
			errors+=("TV_DEPLOY_PUBKEYS: '${k:0:40}...' is not an OpenSSH public key line (one per line, without options)")
			continue
		fi
		material=$(key_material "$k")
		if [[ $material == "$admin_material" ]]; then
			errors+=("TV_DEPLOY_PUBKEYS must be separate keys, not ADMIN_SSH_KEY")
		elif [[ $logins == *" ${material#* } "* ]]; then
			errors+=("TV_DEPLOY_PUBKEYS: '${k:0:40}...' is also a Connect deploy key (DEPLOY_PUBKEYS); use separate keys")
		elif [[ $tv_logins == *" ${material#* } "* ]]; then
			errors+=("TV_DEPLOY_PUBKEYS: the key '${k:0:40}...' is listed twice")
		fi
		tv_logins+="${material#* } "
	done
	for k in "${SIGNING_KEYS[@]}"; do
		is_ssh_pubkey "$k" || continue
		material=$(key_material "$k")
		[[ $tv_logins != *" ${material#* } "* ]] || errors+=("TV_DEPLOY_PUBKEYS: '${k:0:40}...' is also a release signing key; use separate keys")
	done
	if ((${#TV_SIGNING_KEYS[@]} == 0)); then
		errors+=("TV_RELEASE_SIGNING_PUBKEYS is required with TV_APP_HOST: the public key(s) allowed to sign TV app releases (one per line); without it every TV deploy is refused (see vps.env.example)")
	fi
	for k in "${TV_SIGNING_KEYS[@]}"; do
		i=$((i + 1))
		if ! is_ssh_pubkey "$k"; then
			errors+=("TV_RELEASE_SIGNING_PUBKEYS: '${k:0:40}...' is not an OpenSSH public key line (one per line)")
			continue
		fi
		material=$(key_material "$k")
		if [[ $material == "$admin_material" ]]; then
			errors+=("TV_RELEASE_SIGNING_PUBKEYS must not contain ADMIN_SSH_KEY: use a separate signing key")
		elif [[ $logins$tv_logins == *" ${material#* } "* ]]; then
			errors+=("TV_RELEASE_SIGNING_PUBKEYS: '${k:0:40}...' is also a deploy key; signing keys must be separate keys")
		elif [[ $signers == *" ${material#* } "* ]]; then
			errors+=("TV_RELEASE_SIGNING_PUBKEYS: the key '${k:0:40}...' is listed twice")
		fi
		signers+="${material#* } "
		principal=$(signer_principal "$k" "$i")
		if [[ $principals == *" $principal "* ]]; then
			errors+=("TV_RELEASE_SIGNING_PUBKEYS: two keys have the comment '$principal'; give each key its own comment (it names the signer in the logs)")
		fi
		principals+="$principal "
	done
}

warn_backup_encryption() {
	cat >&2 <<'EOF'
WARNING: ************************************************************************
WARNING: BACKUP_AGE_RECIPIENTS is empty: backups are stored UNENCRYPTED. They hold
WARNING: the TSIG secret and every server record; anyone who gets a copy (an
WARNING: off-site copy, a leaked disk image) can read them. Strongly recommended:
WARNING: age-keygen -o yomi-backup.key on your own machine (keep it offline) and
WARNING: put its public key (age1...) in BACKUP_AGE_RECIPIENTS.
WARNING: ************************************************************************
EOF
}

# file_mode <file>: octal permission bits (GNU stat on the VPS, BSD on a Mac).
file_mode() { stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1"; }

load_config() {
	local file=$1 mode
	[[ -f $file ]] || die "config file $file not found (copy vps.env.example to vps.env and fill it in)"
	# vps.env may hold TSIG_SECRET and TMDB_KEY: keep it private.
	mode=$(file_mode "$file")
	if [[ $mode =~ ^[0-7]+$ ]] && ((8#$mode & 8#077)); then
		warn "$file is readable or writable by group/others (mode $mode); changing it to 600"
		chmod 600 "$file" || warn "could not chmod 600 $file; fix its permissions yourself"
	fi
	# shellcheck disable=SC1090
	source "$file"
	validate_config || exit 1
}

# ---------------------------------------------------------------------------
# Derived values for the templates

# hostmaster@yomi.watch -> hostmaster.yomi.watch.
soa_rname() { printf '%s.%s.' "${1%%@*}" "${1#*@}"; }

join_comma() {
	local out="" x
	for x in "$@"; do out+="${out:+,}$x"; done
	printf '%s' "$out"
}

# The template variables below are read by render_template via ${!name}.
# shellcheck disable=SC2034
derive_values() {
	SOA_MNAME="$NS_HOST."
	SOA_RNAME=$(soa_rname "$HOSTMASTER_EMAIL")
	PDNS_LOCAL_ADDRESS="127.0.0.1, $VPS_IPV4"
	[[ -z $VPS_IPV6 ]] || PDNS_LOCAL_ADDRESS+=", ::1, $VPS_IPV6"
	# Transfers need the TSIG key (TSIG-ALLOW-AXFR on the zone), whatever the
	# source address; allow-axfr-ips only lists the explicit unsigned opt-ins.
	# shellcheck disable=SC2086 # word splitting of the lists is intended
	ALLOW_AXFR_IPS=$(join_comma $AXFR_ALLOW_UNSIGNED_IPS)
	# shellcheck disable=SC2086
	ALSO_NOTIFY=$(join_comma $SECONDARY_NOTIFY_IPS)
	if [[ -n $SECONDARY_AXFR_IPS || -n $AXFR_ALLOW_UNSIGNED_IPS ]]; then DISABLE_AXFR=no; else DISABLE_AXFR=yes; fi
	: "${PRIMARY_SETTING:=primary}"
	if [[ -n $ACME_EMAIL ]]; then
		CADDY_EMAIL_LINE="email $ACME_EMAIL"
	else
		CADDY_EMAIL_LINE="# no ACME_EMAIL configured"
	fi
	if [[ -n $AUTO_REBOOT_TIME ]]; then
		AUTO_REBOOT=true
	else
		AUTO_REBOOT=false
		AUTO_REBOOT_TIME=04:30
	fi
	NS_RECORDS="$NS_HOST."
	local ns
	for ns in $SECONDARY_NS; do NS_RECORDS+=" ${ns%.}."; done
	SSH_ALLOW_USERS=$ADMIN_USER
	((${#DEPLOY_KEYS[@]} == 0)) || SSH_ALLOW_USERS+=" $DEPLOY_USER"
	[[ -z $TV_APP_HOST ]] || SSH_ALLOW_USERS+=" $TV_DEPLOY_USER"
	if [[ $DNS_PROVIDER == powerdns ]]; then
		# Loopback (Caddy connects in, yomi-connect calls PowerDNS on 127.0.0.1) and
		# public addresses (the reachability check and the check of a server's
		# public address dial the server); never private, link-local (cloud
		# metadata), CGNAT or multicast networks.
		IP_ACCESS=$'# Loopback and public addresses only: Caddy connects in, PowerDNS on 127.0.0.1,\n# and the checks of servers on their public addresses dial out.\nIPAddressAllow=localhost\nIPAddressDeny=link-local multicast 0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 172.16.0.0/12 192.168.0.0/16 fc00::/7'
	else
		IP_ACCESS="# No IP restriction: the DNS provider's API ($DNS_PROVIDER) is remote."
	fi
}

render_pdns_conf() {
	render_template "$FILES/pdns.conf.tmpl" PDNS_LOCAL_ADDRESS POWERDNS_API_KEY_HASH PDNS_WEBSERVER_PASSWORD_HASH \
		PRIMARY_SETTING DISABLE_AXFR ALLOW_AXFR_IPS ALSO_NOTIFY SOA_MNAME SOA_RNAME
}

# Only the Connect site, plus a second site block when TV_APP_HOST is set.
render_caddyfile() {
	render_template "$FILES/Caddyfile.tmpl" CADDY_EMAIL_LINE CADDY_ADMIN_SOCKET API_HOST
	[[ -z $TV_APP_HOST ]] || render_template "$FILES/Caddyfile-tv-app.tmpl" TV_APP_HOST TV_APP_ROOT
}

render_caddy_dropin() {
	cat <<'EOF'
# Managed by yomi-connect setup-vps.sh: /run/caddy for Caddy's admin API socket
# (admin unix//run/caddy/admin.sock in the Caddyfile; no TCP admin port).
[Service]
RuntimeDirectory=caddy
RuntimeDirectoryMode=0750
EOF
}

render_journald_dropin() {
	cat <<'EOF'
# Managed by yomi-connect setup-vps.sh: keep logs (client IPs) for 30 days at most.
[Journal]
MaxRetentionSec=30day
EOF
}

render_sshd() { render_template "$FILES/sshd-hardening.conf.tmpl" SSH_ALLOW_USERS; }

render_service() { render_template "$FILES/yomi-connect.service.tmpl" LISTEN_PORT IP_ACCESS; }

render_backup_service() { render_template "$FILES/yomi-connect-backup.service.tmpl" BACKUP_DIR; }

# render_signers <setting> <namespace> <checked by> <key>...: an
# allowed_signers file whose keys are only valid for <namespace>.
render_signers() {
	local setting=$1 namespace=$2 checker=$3 k i=0
	shift 3
	printf '# Managed by yomi-connect setup-vps.sh (%s): keys that may\n' "$setting"
	printf '# sign releases (ssh-keygen -Y sign -n %s), checked by %s.\n' "$namespace" "$checker"
	for k in "$@"; do
		i=$((i + 1))
		printf '%s namespaces="%s" %s\n' "$(signer_principal "$k" "$i")" "$namespace" "$(key_material "$k")"
	done
}

render_release_signers() {
	render_signers RELEASE_SIGNING_PUBKEYS "$SIGNING_NAMESPACE" yomi-connect-activate "${SIGNING_KEYS[@]}"
}

render_tv_release_signers() {
	render_signers TV_RELEASE_SIGNING_PUBKEYS "$TV_SIGNING_NAMESPACE" yomi-tv-activate "${TV_SIGNING_KEYS[@]}"
}

render_tv_app_conf() {
	printf '# Managed by yomi-connect setup-vps.sh: read by yomi-tv-activate.\nTV_APP_HOST=%s\n' "$TV_APP_HOST"
}

render_backup_recipients() {
	local r
	printf '# Managed by yomi-connect setup-vps.sh (BACKUP_AGE_RECIPIENTS)\n'
	for r in $BACKUP_AGE_RECIPIENTS; do printf '%s\n' "$r"; done
}

# render_dns_ratelimit <4|6>: the managed block for ufw's before.rules (4) or
# before6.rules (6), inserted after "# End required lines" so it runs before
# ufw's own accept rules. Loopback (the watchdog) and the secondaries are
# exempt; UDP queries and new TCP connections are limited per source address
# (IPv6: per /64). The hash tables are large so that a spoofed flood cannot
# fill them (a full table drops packets).
# dns_ratelimit_exempt: the addresses (IP or CIDR, one per line) that the DNS
# rate limit skips; here the secondaries. setup-secondary.sh overrides it.
dns_ratelimit_exempt() {
	# shellcheck disable=SC2086 # word splitting of the lists is intended
	printf '%s\n' $SECONDARY_AXFR_IPS $SECONDARY_NOTIFY_IPS $AXFR_ALLOW_UNSIGNED_IPS
}

render_dns_ratelimit() {
	local fam=$1 x addr mask=32 name=yomi-dns chain=ufw-before-input tcp_rate
	# before6.rules names its chains ufw6-*.
	[[ $fam == 6 ]] && mask=64 && name=yomi-dns6 && chain=ufw6-before-input
	tcp_rate=$((DNS_RATELIMIT_QPS / 5))
	((tcp_rate >= 2)) || tcp_rate=2
	echo "$UFW_BEGIN"
	echo "# DNS_RATELIMIT_QPS=$DNS_RATELIMIT_QPS queries/s per source over UDP, $tcp_rate new TCP connections/s."
	echo ":yomi-dns-limit - [0:0]"
	echo "-A $chain ! -i lo -p udp --dport 53 -j yomi-dns-limit"
	echo "-A $chain ! -i lo -p tcp --dport 53 --syn -j yomi-dns-limit"
	for x in $(dns_ratelimit_exempt | sort -u); do
		addr=${x%/*}
		if { [[ $fam == 4 ]] && is_ipv4 "$addr"; } || { [[ $fam == 6 ]] && is_ipv6 "$addr"; }; then
			echo "-A yomi-dns-limit -s $x -j RETURN"
		fi
	done
	local common="-m hashlimit --hashlimit-mode srcip --hashlimit-srcmask $mask --hashlimit-htable-size 65536 --hashlimit-htable-max 262144 --hashlimit-htable-expire 60000"
	echo "-A yomi-dns-limit -p udp $common --hashlimit-above $DNS_RATELIMIT_QPS/second --hashlimit-burst $((DNS_RATELIMIT_QPS * 2)) --hashlimit-name $name-udp -j DROP"
	echo "-A yomi-dns-limit -p tcp $common --hashlimit-above $tcp_rate/second --hashlimit-burst $((tcp_rate * 2)) --hashlimit-name $name-tcp -j DROP"
	echo "$UFW_END"
}

# with_block <file> <block file>: prints <file> with the managed block (between
# UFW_BEGIN and UFW_END) replaced by the contents of <block file>, or removed
# when that is empty. The block goes right after "# End required lines".
with_block() {
	awk -v begin="$UFW_BEGIN" -v end="$UFW_END" -v blockfile="$2" '
		BEGIN { while ((getline line < blockfile) > 0) block = block line "\n" }
		$0 == begin { skip = 1; next }
		skip && $0 == end { skip = 0; next }
		skip { next }
		{ print }
		!done && $0 == "# End required lines" { printf "%s", block; done = 1 }
		END { if (!done) exit 3 }' "$1"
}

render_unattended() { render_template "$FILES/unattended-upgrades.conf.tmpl" AUTO_REBOOT AUTO_REBOOT_TIME; }

render_env() {
	cat <<EOF
# Managed by yomi-connect setup-vps.sh; changes are overwritten on re-run.
# The only copy of the PowerDNS API key (PowerDNS itself has a hash of it).
YOMI_CONNECT_ADDR=127.0.0.1:$LISTEN_PORT
YOMI_CONNECT_DB=/var/lib/yomi-connect/yomi-connect.db
YOMI_CONNECT_ZONE=$ZONE
YOMI_CONNECT_TRUSTED_PROXIES=127.0.0.1/32,::1/128
YOMI_CONNECT_ORIGINS=*
YOMI_DNS=$DNS_PROVIDER
POWERDNS_URL=http://127.0.0.1:8081
POWERDNS_API_KEY=$POWERDNS_API_KEY
POWERDNS_SERVER_ID=localhost
TMDB_KEY=$TMDB_KEY
EOF
}

render_ops_env() {
	cat <<EOF
# Managed by yomi-connect setup-vps.sh; read by the backup and watchdog units.
YOMI_ZONE=$ZONE
BACKUP_DIR=$BACKUP_DIR
BACKUP_KEEP_DAYS=$BACKUP_KEEP_DAYS
BACKUP_AGE_RECIPIENTS_FILE=$BACKUP_RECIPIENTS_FILE
EOF
}

render_admin_sudoers() { printf '# Managed by yomi-connect setup-vps.sh\n%s ALL=(ALL:ALL) NOPASSWD: ALL\n' "$ADMIN_USER"; }

render_deploy_sudoers() {
	# The trailing "" allows the command only without arguments.
	printf '# Managed by yomi-connect setup-vps.sh\n%s ALL=(root) NOPASSWD: /usr/local/sbin/yomi-connect-activate ""\n' "$DEPLOY_USER"
}

render_tv_deploy_sudoers() {
	# The trailing "" allows the command only without arguments.
	printf '# Managed by yomi-connect setup-vps.sh\n%s ALL=(root) NOPASSWD: /usr/local/sbin/yomi-tv-activate ""\n' "$TV_DEPLOY_USER"
}

render_tv_deploy_authorized_keys() {
	local k
	printf '# Managed by yomi-connect setup-vps.sh: these keys can only activate a signed TV app release.\n'
	for k in "${TV_DEPLOY_KEYS[@]}"; do
		printf 'restrict,command="sudo -n /usr/local/sbin/yomi-tv-activate" %s\n' "$k"
	done
}

render_deploy_authorized_keys() {
	local k
	printf '# Managed by yomi-connect setup-vps.sh: these keys can only activate a signed release.\n'
	for k in "${DEPLOY_KEYS[@]}"; do
		printf 'restrict,command="sudo -n /usr/local/sbin/yomi-connect-activate" %s\n' "$k"
	done
}

# ---------------------------------------------------------------------------
# Secrets

random_token() { head -c 32 /dev/urandom | base64 | tr -d '\n=' | tr '+/' '-_'; }
random_base64() { head -c 32 /dev/urandom | base64 | tr -d '\n'; }

# shellcheck disable=SC2016 # a regex, not an expansion
SCRYPT_RE='^\$scrypt\$ln=[0-9]+,p=[0-9]+,r=[0-9]+\$[A-Za-z0-9+/=]+\$[A-Za-z0-9+/=]+$'

# pdns_hash: reads a secret on stdin, prints PowerDNS's salted scrypt hash.
# setsid: without a controlling terminal pdnsutil reads stdin, not /dev/tty.
pdns_hash() {
	local hash
	hash=$(setsid -w pdnsutil hash-password 2>/dev/null) || die "pdnsutil hash-password failed"
	[[ $hash =~ $SCRYPT_RE ]] || die "pdnsutil hash-password printed an unexpected hash"
	printf '%s' "$hash"
}

sha256_of() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }

# secret_value <name>: the value stored in the secrets file, or nothing.
secret_value() { [[ -f $SECRETS_FILE ]] && sed -n "s/^$1=//p" "$SECRETS_FILE" | head -n 1 || true; }

# The PowerDNS API key lives in plaintext only in /etc/yomi-connect/env (for
# yomi-connect); PowerDNS's config gets its scrypt hash. The secrets file keeps
# the hashes (plus a sha256 of the key, to notice when it changed) so re-runs
# write identical files. Older setups kept the key in the secrets file; it is
# moved to the env file.
load_secrets() {
	POWERDNS_API_KEY=""
	[[ -f $ETC_DIR/env ]] && POWERDNS_API_KEY=$(sed -n 's/^POWERDNS_API_KEY=//p' "$ETC_DIR/env" | head -n 1)
	[[ -n $POWERDNS_API_KEY ]] || POWERDNS_API_KEY=$(secret_value POWERDNS_API_KEY)
	[[ -n $POWERDNS_API_KEY ]] || POWERDNS_API_KEY=$(random_token)
	local stored_tsig key_sha
	stored_tsig=$(secret_value TSIG_SECRET)
	if [[ -n $SECONDARY_AXFR_IPS && -z $TSIG_SECRET ]]; then
		if [[ -n $stored_tsig ]]; then
			TSIG_SECRET=$stored_tsig
		else
			TSIG_SECRET=$(random_base64)
			GENERATED_TSIG=1
		fi
	fi
	local tsig_to_store=$stored_tsig
	((GENERATED_TSIG)) && tsig_to_store=$TSIG_SECRET

	key_sha=$(sha256_of "$POWERDNS_API_KEY")
	POWERDNS_API_KEY_HASH=$(secret_value POWERDNS_API_KEY_HASH)
	if [[ $(secret_value POWERDNS_API_KEY_SHA256) != "$key_sha" || ! $POWERDNS_API_KEY_HASH =~ $SCRYPT_RE ]]; then
		POWERDNS_API_KEY_HASH=$(printf '%s\n' "$POWERDNS_API_KEY" | pdns_hash)
	fi
	# Protects PowerDNS's own web pages (statistics); only the hash is kept.
	PDNS_WEBSERVER_PASSWORD_HASH=$(secret_value PDNS_WEBSERVER_PASSWORD_HASH)
	if [[ ! $PDNS_WEBSERVER_PASSWORD_HASH =~ $SCRYPT_RE ]]; then
		PDNS_WEBSERVER_PASSWORD_HASH=$(printf '%s\n' "$(random_token)" | pdns_hash)
	fi

	install -d -m 0700 -o root -g root "$ETC_DIR"
	# The env file first: it holds the only copy of the API key.
	write_rendered render_env "$ETC_DIR/env" 0600 root:root
	ENV_CHANGED=$WROTE
	local secrets
	secrets=$({
		echo "# Generated by setup-vps.sh. Reused on every run; keep this file root-only."
		echo "# The PowerDNS API key itself is in $ETC_DIR/env."
		echo "POWERDNS_API_KEY_SHA256=$key_sha"
		echo "POWERDNS_API_KEY_HASH=$POWERDNS_API_KEY_HASH"
		echo "PDNS_WEBSERVER_PASSWORD_HASH=$PDNS_WEBSERVER_PASSWORD_HASH"
		[[ -z $tsig_to_store ]] || echo "TSIG_SECRET=$tsig_to_store"
	})
	write_file "$SECRETS_FILE" 0600 root:root <<<"$secrets"
}

# ---------------------------------------------------------------------------
# Steps

preflight() {
	[[ $(id -u) == 0 ]] || die "run as root: the first time 'ssh -t root@<ip> bash yomi-connect-deploy/$SETUP_SCRIPT', after SSH hardening as the admin: 'ssh -t <admin>@<ip> sudo bash yomi-connect-deploy/$SETUP_SCRIPT'"
	[[ -r /etc/os-release ]] || die "/etc/os-release missing: this is not Debian"
	local id version codename
	# shellcheck source=/dev/null
	read -r id version codename < <(. /etc/os-release && echo "${ID:-none} ${VERSION_ID:-none} ${VERSION_CODENAME:-none}")
	[[ $id == debian ]] || die "this script supports Debian only (found '$id')"
	case "$version" in
	12 | 13) ;;
	*) die "this script supports Debian 12 and 13 (found '$version')" ;;
	esac
	DEBIAN_CODENAME=$codename
	info "Debian $version ($codename), $(dpkg --print-architecture)"
	local addrs
	addrs=$(local_addresses)
	if ! grep -qxF "$VPS_IPV4" <<<"$addrs"; then
		die "VPS_IPV4 $VPS_IPV4 is not configured on any interface (PowerDNS binds to it); check vps.env"
	fi
	if [[ -n $VPS_IPV6 ]] && ! grep -qixF "$VPS_IPV6" <<<"$addrs"; then
		die "VPS_IPV6 $VPS_IPV6 is not configured on any interface; check vps.env or leave it empty"
	fi
}

# One configured address per line (without prefix length).
local_addresses() {
	if command -v ip >/dev/null 2>&1; then
		ip -o addr show | awk '{print $4}' | cut -d/ -f1
	else
		hostname -I | tr ' ' '\n' | grep .
	fi
}

apt_install() {
	DEBIAN_FRONTEND=noninteractive apt-get install -y -q \
		-o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold "$@"
}

# check_key_listing <fingerprint> < `gpg --show-keys --with-colons` output
# Succeeds only if the listing holds exactly one primary key, with that
# fingerprint (apt trusts every key in a Signed-By file, subkeys included).
check_key_listing() {
	awk -F: -v want="$1" '
		$1 == "pub" { pubs++; expect_fpr = 1; next }
		$1 == "fpr" && expect_fpr { primary = $10; expect_fpr = 0; next }
		$1 != "fpr" { expect_fpr = 0 }
		END { exit !(pubs == 1 && primary == want) }'
}

# fetch_key <url> <fingerprint> <dest.asc>
fetch_key() {
	local url=$1 fpr=$2 dest=$3 tmp
	tmp=$(mktemp)
	curl -fsSL --retry 3 "$url" -o "$tmp" || die "could not download $url"
	if ! gpg --show-keys --with-colons "$tmp" 2>/dev/null | check_key_listing "$fpr"; then
		rm -f "$tmp"
		die "the key file from $url is not exactly the expected key $fpr; the repository may have rotated its key: check its documentation and update setup-vps.sh"
	fi
	write_file "$dest" 0644 root:root <"$tmp"
	rm -f "$tmp"
}

install_packages() {
	step "Installing packages"
	export DEBIAN_FRONTEND=noninteractive
	apt-get update -q
	local base=(ca-certificates curl gnupg sudo openssh-server ufw fail2ban python3-systemd
		unattended-upgrades sqlite3 bind9-dnsutils nftables iptables rsync)
	if ! dpkg-query -W -f '${Status}' chrony ntpsec systemd-timesyncd 2>/dev/null | grep -q 'install ok installed'; then
		# Signed requests are rejected with more than 300 s clock skew.
		base+=(systemd-timesyncd)
	fi
	# age encrypts the backups (BACKUP_AGE_RECIPIENTS).
	[[ -z $BACKUP_AGE_RECIPIENTS ]] || base+=(age)
	apt_install "${base[@]}"

	install -d -m 0755 /etc/apt/keyrings
	fetch_key "$PDNS_KEY_URL" "$PDNS_KEY_FPR" /etc/apt/keyrings/powerdns.asc
	write_file /etc/apt/sources.list.d/powerdns.sources 0644 root:root <<EOF
# Managed by yomi-connect setup-vps.sh
Types: deb
URIs: https://repo.powerdns.com/debian
Suites: $DEBIAN_CODENAME-auth-$PDNS_SERIES
Components: main
Signed-By: /etc/apt/keyrings/powerdns.asc
EOF
	write_file /etc/apt/preferences.d/yomi-powerdns 0644 root:root <"$FILES/powerdns.pref"
	fetch_key "$CADDY_KEY_URL" "$CADDY_KEY_FPR" /etc/apt/keyrings/caddy-stable.asc
	write_file /etc/apt/sources.list.d/caddy-stable.sources 0644 root:root <<'EOF'
# Managed by yomi-connect setup-vps.sh
Types: deb
URIs: https://dl.cloudsmith.io/public/caddy/stable/deb/debian
Suites: any-version
Components: main
Signed-By: /etc/apt/keyrings/caddy-stable.asc
EOF
	apt-get update -q
	apt_install pdns-server pdns-backend-sqlite3 caddy

	local v
	v=$(dpkg-query -W -f '${Version}' pdns-server)
	dpkg --compare-versions "$v" ge "$PDNS_MIN_VERSION" ||
		die "pdns-server $v is installed, yomi-connect needs $PDNS_MIN_VERSION or newer (check /etc/apt/preferences.d/yomi-powerdns and apt-cache policy pdns-server)"
	info "pdns-server $v, caddy $(dpkg-query -W -f '${Version}' caddy)"
	check_upgrade_origins
}

# apt_origin_of <URL part> < `apt-cache policy` output: prints the Origin
# ("o=" field of the release line) of the first source whose URL contains it.
apt_origin_of() {
	awk -v url="$1" '
		index($0, url) && $NF == "Packages" { want = 1; next }
		want && $1 == "release" { n = split($2, f, ","); for (i = 1; i <= n; i++) if (f[i] ~ /^o=/) { print substr(f[i], 3); exit } }
		{ want = 0 }'
}

# unattended-upgrades only updates packages whose repository Origin matches
# 52yomi-unattended-upgrades; warn if a repository changed its Origin.
check_upgrade_origins() {
	local policy url want got
	policy=$(apt-cache policy 2>/dev/null) || return 0
	while read -r url want; do
		got=$(apt_origin_of "$url" <<<"$policy")
		if [[ $got != "$want" ]]; then
			warn "unattended-upgrades will NOT update packages from $url: its Origin is '${got:-unknown}', the config expects '$want' (update files/unattended-upgrades.conf.tmpl; check with: unattended-upgrade --dry-run -d)"
		fi
	done <<'EOF'
repo.powerdns.com/debian PowerDNS
dl.cloudsmith.io/public/caddy/stable cloudsmith/caddy/stable
EOF
}

setup_admin() {
	step "Admin user $ADMIN_USER"
	if ! id "$ADMIN_USER" >/dev/null 2>&1; then
		useradd --create-home --shell /bin/bash --groups sudo "$ADMIN_USER"
		info "created $ADMIN_USER"
	elif ! id -nG "$ADMIN_USER" | tr ' ' '\n' | grep -qx sudo; then
		usermod -aG sudo "$ADMIN_USER"
		info "added $ADMIN_USER to the sudo group"
	fi
	local home group
	home=$(getent passwd "$ADMIN_USER" | cut -d: -f6)
	group=$(id -gn "$ADMIN_USER")
	[[ -d $home ]] || die "home directory $home of $ADMIN_USER does not exist"
	install -d -m 0700 -o "$ADMIN_USER" -g "$group" "$home/.ssh"
	local ak="$home/.ssh/authorized_keys"
	touch "$ak"
	if ! grep -qF "$(key_material "$ADMIN_SSH_KEY")" "$ak"; then
		printf '%s\n' "$ADMIN_SSH_KEY" >>"$ak"
		info "added ADMIN_SSH_KEY to $ak"
	fi
	chown "$ADMIN_USER:$group" "$ak"
	chmod 0600 "$ak"

	local sudoers=/etc/sudoers.d/90-yomi-admin
	if [[ $ADMIN_SUDO == nopasswd ]]; then
		install_sudoers "$sudoers" "$(render_admin_sudoers)"
	else
		rm -f "$sudoers"
		if [[ $(passwd -S "$ADMIN_USER" | awk '{print $2}') != P ]]; then
			if [[ -t 0 ]]; then
				info "ADMIN_SUDO=password: set a password for $ADMIN_USER (used by sudo only, not for SSH)"
				passwd "$ADMIN_USER"
			else
				die "ADMIN_SUDO=password but $ADMIN_USER has no password; run interactively (ssh -t) or set one with passwd"
			fi
		fi
	fi
}

# install_sudoers <file> <content>: validated with visudo before installing.
install_sudoers() {
	local file=$1 content=$2 tmp
	tmp=$(mktemp)
	printf '%s\n' "$content" >"$tmp"
	visudo -cqf "$tmp" || {
		rm -f "$tmp"
		die "generated sudoers file for $file is invalid"
	}
	write_file "$file" 0440 root:root <"$tmp"
	rm -f "$tmp"
}

setup_unattended_upgrades() {
	step "Unattended upgrades"
	write_rendered render_unattended /etc/apt/apt.conf.d/52yomi-unattended-upgrades 0644 root:root
	if [[ $AUTO_REBOOT == true ]]; then
		info "updates install daily; automatic reboot when needed at $AUTO_REBOOT_TIME"
	else
		info "updates install daily; no automatic reboots (check /var/run/reboot-required)"
	fi
}

setup_fail2ban() {
	step "fail2ban (SSH)"
	write_file /etc/fail2ban/jail.d/yomi.local 0644 root:root <"$FILES/fail2ban-yomi.local"
	local changed=$WROTE
	fail2ban-client --test >/dev/null || die "fail2ban configuration test failed (fail2ban-client --test)"
	svc enable fail2ban
	if ((changed)); then svc restart fail2ban; else svc start fail2ban; fi
}

# Server port of the SSH session this script runs in, or nothing. sudo's
# env_reset drops SSH_CONNECTION (re-runs go through `sudo` as the admin),
# so look for it in the environment of the ancestor processes too.
session_ssh_port() {
	local conn=${SSH_CONNECTION:-} pid=$$ i
	for ((i = 0; i < 20; i++)); do
		[[ -z $conn ]] || break
		pid=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ') || break
		if [[ ! $pid =~ ^[0-9]+$ ]] || ((pid <= 1)); then break; fi
		conn=$(tr '\0' '\n' <"/proc/$pid/environ" 2>/dev/null | sed -n 's/^SSH_CONNECTION=//p' | head -n 1) || conn=""
	done
	awk '{print $4}' <<<"$conn"
}

# The command to check the admin login before sshd is hardened.
admin_check_command() {
	if [[ $ADMIN_SUDO == password ]]; then
		printf "ssh -t %s@%s 'sudo -v && echo OK'\n" "$ADMIN_USER" "$VPS_IPV4"
	else
		printf 'ssh %s@%s sudo -n true && echo OK\n' "$ADMIN_USER" "$VPS_IPV4"
	fi
}

# Ports sshd listens on, plus the port of the current SSH session, so the
# firewall can never cut off the connection this script runs in.
detect_ssh_ports() {
	local ports session_port
	ports=$(sshd -T 2>/dev/null | awk '$1 == "port" {print $2}') || true
	session_port=$(session_ssh_port)
	# shellcheck disable=SC2086 # split into one port per line
	ports=$(printf '%s\n' $ports $session_port | grep -E '^[0-9]+$' | sort -un | tr '\n' ' ') || true
	SSH_PORTS=${ports:-22}
	SSH_PORTS=${SSH_PORTS% }
}

# firewall_rules: the ports opened besides SSH, one "<port[/proto]> <comment>"
# per line. setup-secondary.sh overrides it.
firewall_rules() {
	printf '%s\n' '53 DNS (PowerDNS)' '80/tcp HTTP (Caddy, ACME)' '443/tcp HTTPS (Caddy)' '443/udp HTTP/3 (Caddy)'
}

setup_firewall() {
	step "Firewall (ufw)"
	detect_ssh_ports
	local rules
	rules=$(firewall_rules | awk '{print $1}' | paste -sd ' ' -)
	if [[ $NO_SYSTEMD == 1 ]]; then
		info "(test mode, skipped) ufw: allow ${SSH_PORTS// /,}/tcp $rules"
		local backups
		backups=$(mktemp -d)
		write_dns_ratelimit "$backups"
		rm -rf "$backups"
		return 0
	fi
	local p comment
	# SSH first, so enabling the firewall can never cut off this session.
	for p in $SSH_PORTS; do
		ufw allow "$p/tcp" comment 'SSH' >/dev/null
	done
	while read -r p comment; do
		ufw allow "$p" comment "$comment" >/dev/null
	done < <(firewall_rules)
	ufw default deny incoming >/dev/null
	ufw default allow outgoing >/dev/null
	if [[ -n $VPS_IPV6 ]] && grep -q '^IPV6=no' /etc/default/ufw; then
		warn "IPV6=no in /etc/default/ufw: IPv6 traffic is not filtered by ufw"
	fi
	local backups
	backups=$(mktemp -d)
	write_dns_ratelimit "$backups"
	local enable_rc=0
	if ufw status | grep -q '^Status: active'; then
		ufw reload >/dev/null || enable_rc=$?
	else
		ufw --force enable >/dev/null || enable_rc=$?
	fi
	if ((enable_rc)); then
		restore_ufw_rules "$backups"
		die "ufw rejected the rules (DNS rate limit in /etc/ufw/before*.rules?); restored the previous rules. Set DNS_RATELIMIT_QPS=0 to skip the rate limit"
	fi
	rm -rf "$backups"
	info "allowed: SSH (${SSH_PORTS// /, }/tcp), ${rules// /, } (a port without a protocol: tcp+udp); everything else incoming is denied"
	if [[ $DNS_RATELIMIT_QPS != 0 ]]; then
		info "DNS rate limit: $DNS_RATELIMIT_QPS queries/s per source (secondaries exempt)"
	fi
}

# write_dns_ratelimit <backup dir>: installs (or removes, with
# DNS_RATELIMIT_QPS=0) the managed block in before.rules and before6.rules,
# keeping copies of the previous files in <backup dir>.
write_dns_ratelimit() {
	local backups=$1 fam file block content
	for fam in 4 6; do
		file=/etc/ufw/before.rules
		[[ $fam == 6 ]] && file=/etc/ufw/before6.rules
		[[ -f $file ]] || { warn "$file not found; no DNS rate limit for IPv$fam"; continue; }
		block=$(mktemp)
		[[ $DNS_RATELIMIT_QPS == 0 ]] || render_dns_ratelimit "$fam" >"$block"
		if ! content=$(with_block "$file" "$block"); then
			rm -f "$block"
			warn "$file has no '# End required lines' marker; no DNS rate limit for IPv$fam"
			continue
		fi
		rm -f "$block"
		cp -p "$file" "$backups/$fam"
		write_file "$file" 0640 root:root <<<"$content"
	done
}

restore_ufw_rules() {
	local backups=$1
	[[ -f $backups/4 ]] && cp -p "$backups/4" /etc/ufw/before.rules
	[[ -f $backups/6 ]] && cp -p "$backups/6" /etc/ufw/before6.rules
	rm -rf "$backups"
	ufw reload >/dev/null 2>&1 || true
}

# Makes sure the admin can log in with the key before password and root
# login are switched off. The current session stays open either way.
harden_ssh() {
	step "SSH hardening"
	local home ak
	home=$(getent passwd "$ADMIN_USER" | cut -d: -f6)
	ak="$home/.ssh/authorized_keys"
	grep -qF "$(key_material "$ADMIN_SSH_KEY")" "$ak" || die "ADMIN_SSH_KEY is not in $ak; not touching sshd"
	sudo -l -U "$ADMIN_USER" 2>/dev/null | grep -q '(ALL' || die "$ADMIN_USER cannot use sudo; not touching sshd"
	grep -Eiq '^[[:space:]]*Include[[:space:]]+/etc/ssh/sshd_config\.d/\*\.conf' /etc/ssh/sshd_config ||
		die "/etc/ssh/sshd_config does not include /etc/ssh/sshd_config.d/*.conf; add that line at the top and re-run"

	local rendered
	rendered=$(render_sshd)
	if [[ -f $SSHD_DROPIN ]] && cmp -s <(printf '%s\n' "$rendered") "$SSHD_DROPIN"; then
		info "already hardened ($SSHD_DROPIN)"
		SSH_HARDENED=1
		return 0
	fi

	if ((!ASSUME_YES)); then
		if [[ -t 0 ]]; then
			cat <<EOF

    Next: password and root login over SSH are switched off, and only
    $SSH_ALLOW_USERS may log in (AllowUsers). Before that, open a NEW
    terminal and check that this works (keep this one open):

        $(admin_check_command)

EOF
			local answer
			read -r -p "    Did it print OK? Type 'yes' to harden sshd, anything else to skip: " answer
			if [[ $answer != yes ]]; then
				warn "sshd NOT hardened; re-run $SETUP_SCRIPT once the admin login works"
				return 0
			fi
		else
			warn "sshd NOT hardened: no terminal to confirm the admin login. Re-run with ssh -t, or with --yes once '$(admin_check_command)' works"
			return 0
		fi
	fi

	local backup=""
	if [[ -f $SSHD_DROPIN ]]; then
		backup=$(mktemp)
		cp -p "$SSHD_DROPIN" "$backup"
	fi
	write_file "$SSHD_DROPIN" 0644 root:root <<<"$rendered"
	if ! sshd -t; then
		if [[ -n $backup ]]; then mv -f "$backup" "$SSHD_DROPIN"; else rm -f "$SSHD_DROPIN"; fi
		die "sshd -t rejected the hardened configuration; restored the previous state, sshd was not reloaded"
	fi
	[[ -z $backup ]] || rm -f "$backup"

	local effective
	effective=$(sshd -T -C "user=$ADMIN_USER,host=localhost,addr=127.0.0.1")
	grep -qx 'pubkeyauthentication yes' <<<"$effective" || die "sshd would not accept public keys for $ADMIN_USER; check /etc/ssh/sshd_config.d (sshd not reloaded)"
	grep -qx 'permitrootlogin no' <<<"$effective" || warn "another sshd setting overrides PermitRootLogin (check /etc/ssh/sshd_config.d for files sorting before 10-)"
	grep -qx 'passwordauthentication no' <<<"$effective" || warn "another sshd setting overrides PasswordAuthentication (check /etc/ssh/sshd_config.d)"

	if [[ $NO_SYSTEMD == 1 ]]; then
		info "(test mode, skipped) reloading sshd"
	elif systemctl is-active --quiet ssh.service; then
		systemctl reload ssh.service
		info "sshd reloaded (existing sessions stay open)"
	else
		info "ssh.service is not running as a daemon (socket activation?); new connections use the new settings"
	fi
	SSH_HARDENED=1
}

pdnsutil_as_pdns() { runuser -u pdns -- pdnsutil "$@"; }

# Same as `pdnsutil import-tsig-key`, but the secret goes through stdin
# instead of the command line (visible in ps). The values are validated
# (no quotes); PowerDNS stores names lowercase without the trailing dot.
import_tsig_key() {
	runuser -u pdns -- sqlite3 "$PDNS_DB" <<EOF
BEGIN;
DELETE FROM tsigkeys WHERE name = '$TSIG_KEY_NAME';
INSERT INTO tsigkeys (name, algorithm, secret) VALUES ('$TSIG_KEY_NAME', '$TSIG_ALGORITHM', '$TSIG_SECRET');
COMMIT;
EOF
}

zone_fingerprint() { pdnsutil_as_pdns list-zone "$ZONE" 2>/dev/null | grep -v -w SOA | sort; }

setup_powerdns() {
	step "PowerDNS ($ZONE)"
	if [[ -f /etc/powerdns/pdns.d/bind.conf ]]; then
		mv -f /etc/powerdns/pdns.d/bind.conf /etc/powerdns/pdns.d/bind.conf.disabled-by-yomi
		info "disabled the bind backend (pdns.d/bind.conf -> bind.conf.disabled-by-yomi)"
	fi
	if pdns_server --config=default 2>/dev/null | grep -q '^# primary='; then
		PRIMARY_SETTING=primary
	else
		PRIMARY_SETTING=master
	fi
	write_rendered render_pdns_conf /etc/powerdns/pdns.d/yomi.conf 0640 root:pdns
	local conf_changed=$WROTE

	if [[ ! -s $PDNS_DB ]]; then
		[[ -f $PDNS_SCHEMA ]] || die "PowerDNS SQLite schema not found at $PDNS_SCHEMA"
		install -d -o pdns -g pdns -m 0750 "$(dirname "$PDNS_DB")"
		runuser -u pdns -- sqlite3 "$PDNS_DB" <"$PDNS_SCHEMA"
		chmod 0640 "$PDNS_DB"
		info "created $PDNS_DB"
	fi

	local new_zone=0 before after
	if ! pdnsutil_as_pdns list-all-zones 2>/dev/null | sed 's/\.$//' | grep -qxF "$ZONE"; then
		pdnsutil_as_pdns create-zone "$ZONE" "$NS_HOST." >/dev/null
		pdnsutil_as_pdns replace-rrset "$ZONE" @ SOA 3600 \
			"$SOA_MNAME $SOA_RNAME $(date +%Y%m%d)01 10800 3600 604800 60" >/dev/null
		new_zone=1
		info "created zone $ZONE"
	fi
	before=$(zone_fingerprint)
	pdnsutil_as_pdns set-kind "$ZONE" primary >/dev/null
	pdnsutil_as_pdns set-meta "$ZONE" SOA-EDIT-API DEFAULT >/dev/null
	# shellcheck disable=SC2086 # one argument per NS name
	pdnsutil_as_pdns replace-rrset "$ZONE" @ NS 3600 $NS_RECORDS >/dev/null
	if [[ -n $PSL_TXT ]]; then
		pdnsutil_as_pdns replace-rrset "$ZONE" _psl TXT 3600 "\"$PSL_TXT\"" >/dev/null
	else
		pdnsutil_as_pdns delete-rrset "$ZONE" _psl TXT >/dev/null 2>&1 || true
	fi
	if [[ -n $SECONDARY_AXFR_IPS ]]; then
		import_tsig_key
		pdnsutil_as_pdns set-meta "$ZONE" TSIG-ALLOW-AXFR "$TSIG_KEY_NAME" >/dev/null
	else
		pdnsutil_as_pdns set-meta "$ZONE" TSIG-ALLOW-AXFR >/dev/null
	fi
	after=$(zone_fingerprint)
	if ((!new_zone)) && [[ $before != "$after" ]]; then
		pdnsutil_as_pdns increase-serial "$ZONE" >/dev/null
		info "zone changed; SOA serial increased"
	fi
	pdnsutil_as_pdns check-zone "$ZONE" || die "pdnsutil check-zone $ZONE reported errors"
	chown pdns:pdns "$PDNS_DB"* 2>/dev/null || true

	svc enable pdns
	if ((conf_changed)); then svc restart pdns; else svc start pdns; fi
	if [[ $NO_SYSTEMD != 1 ]]; then
		for _ in $(seq 1 10); do
			[[ -n $(dig +short +time=1 +tries=1 @127.0.0.1 "$ZONE" SOA 2>/dev/null) ]] && break
			sleep 1
		done
		[[ -n $(dig +short +time=2 +tries=1 @127.0.0.1 "$ZONE" SOA 2>/dev/null) ]] ||
			die "PowerDNS does not answer for $ZONE on 127.0.0.1 (journalctl -u pdns)"
		# -H @file keeps the key out of the process list.
		curl -fsS -o /dev/null -H @<(printf 'X-API-Key: %s\n' "$POWERDNS_API_KEY") "http://127.0.0.1:8081/api/v1/servers/localhost/zones/$ZONE." ||
			die "PowerDNS API does not answer on 127.0.0.1:8081 (journalctl -u pdns)"
		info "PowerDNS answers DNS and API queries"
	fi
}

setup_caddy() {
	step "Caddy ($API_HOST${TV_APP_HOST:+, $TV_APP_HOST})"
	local tmp
	if [[ -n $TV_APP_HOST ]]; then
		# yomi-tv-activate installs releases here; until the first one there
		# is no `current` and Caddy answers 404.
		install -d -m 0755 -o root -g root "$TV_APP_ROOT" "$TV_APP_ROOT/releases"
		info "TV app: $TV_APP_ROOT/releases (releases via yomi-tv-activate)"
	fi
	tmp=$(mktemp)
	render_caddyfile >"$tmp"
	caddy adapt --adapter caddyfile --config "$tmp" >/dev/null 2>&1 || {
		caddy adapt --adapter caddyfile --config "$tmp" || true
		rm -f "$tmp"
		die "generated Caddyfile is invalid"
	}
	write_file /etc/caddy/Caddyfile 0644 root:root <"$tmp"
	local caddyfile_changed=$WROTE
	rm -f "$tmp"
	write_rendered render_caddy_dropin "$CADDY_DROPIN" 0644 root:root
	local dropin_changed=$WROTE
	((dropin_changed)) && svc daemon-reload
	svc enable caddy
	if ((dropin_changed)); then
		# The admin API moves to a socket in /run/caddy, which only exists after
		# a restart; a reload would look for the new socket and fail.
		svc restart caddy
	elif ((caddyfile_changed)); then
		# ExecReload runs `caddy reload`, which reads the admin address
		# (the socket) from the new Caddyfile.
		svc reload caddy || svc restart caddy
	else
		svc start caddy
	fi
	info "Caddy admin API: unix socket $CADDY_ADMIN_SOCKET (no TCP port)"
}

setup_journald() {
	step "Journal retention"
	write_rendered render_journald_dropin "$JOURNALD_DROPIN" 0644 root:root
	if ((WROTE)); then svc restart systemd-journald; fi
	info "journal entries older than 30 days are removed (client IPs in the access logs)"
}

setup_yomi_connect() {
	step "yomi-connect service"
	if ! id yomi-connect >/dev/null 2>&1; then
		useradd --system --user-group --home-dir /var/lib/yomi-connect --no-create-home \
			--shell /usr/sbin/nologin yomi-connect
		info "created system user yomi-connect"
	fi
	install -d -m 0755 -o root -g root "$APP_DIR" "$APP_DIR/releases"
	install -d -m 0700 -o root -g root "$ETC_DIR"
	local env_changed=$ENV_CHANGED
	write_rendered render_ops_env "$ETC_DIR/ops.env" 0644 root:root
	# Read by yomi-connect-activate before anything is installed.
	write_rendered render_release_signers "$RELEASE_SIGNERS_FILE" 0644 root:root
	info "release signers: ${#SIGNING_KEYS[@]} key(s) in $RELEASE_SIGNERS_FILE"
	if [[ -n $BACKUP_AGE_RECIPIENTS ]]; then
		write_rendered render_backup_recipients "$BACKUP_RECIPIENTS_FILE" 0644 root:root
		info "backups are encrypted with age to: $BACKUP_AGE_RECIPIENTS"
	elif [[ -f $BACKUP_RECIPIENTS_FILE ]]; then
		rm -f "$BACKUP_RECIPIENTS_FILE"
		info "removed $BACKUP_RECIPIENTS_FILE (BACKUP_AGE_RECIPIENTS is empty)"
	fi
	# The backup unit can only write here (ProtectSystem=strict).
	install -d -m 0711 -o root -g root "$BACKUP_DIR"

	local s
	for s in activate backup watchdog; do
		write_file "/usr/local/sbin/yomi-connect-$s" 0755 root:root <"$SCRIPT_DIR/$s.sh"
	done
	local units_changed=0
	write_rendered render_service /etc/systemd/system/yomi-connect.service 0644 root:root
	((WROTE)) && units_changed=1
	write_rendered render_backup_service /etc/systemd/system/yomi-connect-backup.service 0644 root:root
	((WROTE)) && units_changed=1
	for s in yomi-connect-backup.timer yomi-connect-watchdog.service yomi-connect-watchdog.timer; do
		write_file "/etc/systemd/system/$s" 0644 root:root <"$FILES/$s"
		((WROTE)) && units_changed=1
	done
	((units_changed)) && svc daemon-reload
	svc enable yomi-connect.service
	svc enable --now yomi-connect-backup.timer yomi-connect-watchdog.timer
	if [[ -x $APP_DIR/current/yomi-connect ]] && ((env_changed || units_changed)); then
		svc restart yomi-connect.service
		info "restarted yomi-connect (configuration changed)"
	elif [[ ! -e $APP_DIR/current ]]; then
		info "no release installed yet; the first deploy starts the service"
	fi
}

setup_deploy_user() {
	step "Deploy user ($DEPLOY_USER)"
	if ((${#DEPLOY_KEYS[@]} == 0)); then
		info "skipped: DEPLOY_SSH_KEY and DEPLOY_PUBKEYS are empty"
		return 0
	fi
	local home
	home=$(restricted_user_home "$DEPLOY_USER")
	write_rendered render_deploy_authorized_keys "$home/.ssh/authorized_keys" 0644 root:root
	install_sudoers /etc/sudoers.d/yomi-connect-deploy "$(render_deploy_sudoers)"
	info "${#DEPLOY_KEYS[@]} deploy key(s); they can only run: sudo /usr/local/sbin/yomi-connect-activate (signed releases only)"
}

# restricted_user_home <user>: creates the user (no password, not in a
# privileged group) and a root-owned ~/.ssh, so the user cannot change its
# own key options; prints the home directory.
restricted_user_home() {
	local user=$1 home
	if ! id "$user" >/dev/null 2>&1; then
		useradd --create-home --shell /bin/sh "$user"
		info "created $user (no password, key login only)" >&2
	fi
	if id -nG "$user" | tr ' ' '\n' | grep -qxE 'sudo|adm|root'; then
		die "$user is in a privileged group; remove it (gpasswd -d $user <group>) and re-run"
	fi
	home=$(getent passwd "$user" | cut -d: -f6)
	install -d -m 0755 -o root -g root "$home/.ssh"
	printf '%s\n' "$home"
}

# The TV app's releases: yomi-tv-activate, its signers and config, and the
# deploy-tv user. Without TV_APP_HOST a deploy-tv user of an earlier run
# loses its keys and its sudo rule.
setup_tv_deploy() {
	step "TV app deploys ($TV_DEPLOY_USER)"
	if [[ -z $TV_APP_HOST ]]; then
		if [[ -f $TV_DEPLOY_SUDOERS ]]; then
			rm -f "$TV_DEPLOY_SUDOERS"
			local old_home
			old_home=$(getent passwd "$TV_DEPLOY_USER" | cut -d: -f6 || true)
			[[ -z $old_home ]] || rm -f "$old_home/.ssh/authorized_keys"
			info "TV_APP_HOST is empty: removed the sudo rule and keys of $TV_DEPLOY_USER"
		else
			info "skipped: TV_APP_HOST is empty"
		fi
		return 0
	fi
	install -d -m 0700 -o root -g root "$ETC_DIR"
	write_rendered render_tv_app_conf "$TV_APP_CONF" 0644 root:root
	# Read by yomi-tv-activate before anything is installed.
	write_rendered render_tv_release_signers "$TV_RELEASE_SIGNERS_FILE" 0644 root:root
	info "TV release signers: ${#TV_SIGNING_KEYS[@]} key(s) in $TV_RELEASE_SIGNERS_FILE"
	write_file /usr/local/sbin/yomi-tv-activate 0755 root:root <"$SCRIPT_DIR/tv-activate.sh"
	local home
	home=$(restricted_user_home "$TV_DEPLOY_USER")
	write_rendered render_tv_deploy_authorized_keys "$home/.ssh/authorized_keys" 0644 root:root
	install_sudoers "$TV_DEPLOY_SUDOERS" "$(render_tv_deploy_sudoers)"
	info "${#TV_DEPLOY_KEYS[@]} TV deploy key(s); they can only run: sudo /usr/local/sbin/yomi-tv-activate (signed TV releases only)"
}

known_hosts_lines() {
	local host=$VPS_IPV4 f p
	for p in $SSH_PORTS; do
		[[ $p == 22 ]] || host="[$VPS_IPV4]:$p"
		break
	done
	for f in /etc/ssh/ssh_host_ed25519_key.pub /etc/ssh/ssh_host_ecdsa_key.pub /etc/ssh/ssh_host_rsa_key.pub; do
		[[ -f $f ]] && printf '%s %s\n' "$host" "$(cut -d' ' -f1,2 "$f")"
	done
}

record() { printf '    %-28s %-5s %s\n' "$1" "$2" "$3"; }

print_summary() {
	local ns arch port
	arch=$(dpkg --print-architecture)
	port=${SSH_PORTS%% *}
	cat <<EOF

==============================================================================
 Setup finished.
==============================================================================

1. DNS at the registrar.
   Records in the zone of these host names (e.g. yomi.watch):

EOF
	record "$API_HOST." A "$VPS_IPV4"
	[[ -z $VPS_IPV6 ]] || record "$API_HOST." AAAA "$VPS_IPV6"
	record "$NS_HOST." A "$VPS_IPV4"
	[[ -z $VPS_IPV6 ]] || record "$NS_HOST." AAAA "$VPS_IPV6"
	if [[ -n $TV_APP_HOST ]]; then
		record "$TV_APP_HOST." A "$VPS_IPV4"
		[[ -z $VPS_IPV6 ]] || record "$TV_APP_HOST." AAAA "$VPS_IPV6"
	fi
	cat <<EOF

   Delegation of $ZONE: these name servers (for a domain of its own like
   yomi.direct, as its name servers at its registrar; for a subdomain, as NS
   records in its parent zone):

EOF
	for ns in $NS_RECORDS; do
		record "$ZONE." NS "$ns"
	done
	if [[ -n $SECONDARY_AXFR_IPS ]]; then
		cat <<EOF

2. Secondary DNS: add $ZONE as a secondary (slave) zone with
    primary (master) IP: $VPS_IPV4${VPS_IPV6:+ and $VPS_IPV6}
    TSIG key name:       $TSIG_KEY_NAME
    TSIG algorithm:      $TSIG_ALGORITHM
    (zone transfers without this key are refused)
EOF
		if ((GENERATED_TSIG)); then
			printf '    TSIG secret:         %s\n' "$TSIG_SECRET"
			printf '    (generated now and shown only this once; stored in %s)\n' "$SECRETS_FILE"
		else
			printf '    TSIG secret:         the one in vps.env, or: sudo grep TSIG_SECRET %s\n' "$SECRETS_FILE"
		fi
	else
		printf '\n2. Secondary DNS: none configured (SECONDARY_NS / SECONDARY_AXFR_IPS in vps.env).\n'
	fi
	cat <<EOF

3. GitHub (repository Settings). Restrict both environments to tags v*
   (Deployment branches and tags) and add required reviewers:
    Environment "production":
      VPS_SSH_KEY         contents of the PRIVATE CI deploy key (~/.ssh/yomi-connect-deploy)
      VPS_KNOWN_HOSTS     these lines:
EOF
	known_hosts_lines | sed 's/^/                            /'
	cat <<EOF
    Environment "release-signing" (a different environment, so a leaked
    deploy key alone cannot get a binary accepted):
      RELEASE_SIGNING_KEY contents of the PRIVATE CI signing key
                          (~/.ssh/yomi-connect-release-ci; its .pub is in RELEASE_SIGNING_PUBKEYS)
    Variables (Actions -> Variables):
      VPS_HOST            $VPS_IPV4
      VPS_ARCH            $arch
EOF
	[[ $port == 22 ]] || printf '      VPS_SSH_PORT        %s\n' "$port"
	((${#DEPLOY_KEYS[@]})) || printf '    NOTE: DEPLOY_SSH_KEY/DEPLOY_PUBKEYS are empty, so deploys are not possible yet.\n'
	cat <<EOF

4. Publish a GitHub release (tag like v1.0.0) to build, sign and deploy.
   Manual deploy from a checkout (your own deploy and signing keys): save the
   host key lines above as ~/.ssh/yomi-connect-known_hosts, then
     deploy/deploy.sh --host $VPS_IPV4
EOF
	if [[ -n $TV_APP_HOST ]]; then
		cat <<EOF
   TV app ($TV_APP_HOST): in the yomi-tv repository's settings, the same two
   environments, restricted to tags v* with required reviewers:
    Environment "production":
      VPS_SSH_KEY         contents of the PRIVATE TV CI deploy key (~/.ssh/yomi-tv-deploy;
                          its .pub is in TV_DEPLOY_PUBKEYS; it logs in as $TV_DEPLOY_USER)
      VPS_KNOWN_HOSTS     the host key lines above
    Environment "release-signing":
      RELEASE_SIGNING_KEY contents of the PRIVATE TV CI signing key
                          (~/.ssh/yomi-tv-release-ci; its .pub is in TV_RELEASE_SIGNING_PUBKEYS)
    Variables: VPS_HOST $VPS_IPV4$([[ $port == 22 ]] || printf ', VPS_SSH_PORT %s' "$port")
   Publish a yomi-tv release (tag like v0.1.0) to build, sign and deploy it.
   Manual TV deploy from this checkout (yomi-tv next to it):
     deploy/deploy-tv.sh --host $VPS_IPV4 --build
   Releases and rollback (as $ADMIN_USER, with sudo):
     deploy/deploy-tv.sh --host $VPS_IPV4 --list
     deploy/deploy-tv.sh --host $VPS_IPV4 --switch <version>
EOF
	fi
	cat <<EOF

5. Verify:
    dig +norecurse @$VPS_IPV4 $ZONE SOA        # answer with the aa flag
    dig +norecurse @$VPS_IPV4 $ZONE NS
    dig $NS_HOST A                              # after the registrar records
    dig +trace $ZONE NS                         # delegation from the parent zone
EOF
	for ns in $SECONDARY_NS; do
		printf '    dig +norecurse @%s %s SOA   # same serial as on %s\n' "${ns%.}" "$ZONE" "$NS_HOST"
	done
	cat <<EOF
    curl -sS -o /dev/null -w '%{http_code}\\n' https://$API_HOST/v1/config   # any HTTP status: TLS works (/healthz is not public)
EOF
	[[ -z $TV_APP_HOST ]] || cat <<EOF
    curl -sS -o /dev/null -w '%{http_code}\\n' https://$TV_APP_HOST/   # TV app: 404 until the first TV release, then 200
EOF
	cat <<EOF
    ssh $ADMIN_USER@$VPS_IPV4 curl -fsS 127.0.0.1:$LISTEN_PORT/healthz   # after the first release
    sudo systemctl status yomi-connect pdns caddy
    sudo ufw status verbose && sudo fail2ban-client status sshd
    systemctl list-timers 'yomi-connect-*'
    Then pair a TV from yomi-server with the "Automatic" address option.
EOF
	[[ -n $BACKUP_AGE_RECIPIENTS ]] || { echo; warn_backup_encryption; }
	print_ssh_status
}

# How to log in and re-run, or that SSH still has to be hardened.
print_ssh_status() {
	if ((SSH_HARDENED)); then
		printf '\nSSH: root and password logins are off; log in as %s with your key.\n' "$ADMIN_USER"
		printf 'Re-run later from your checkout (copies the files afresh, then runs this setup as %s):\n' "$ADMIN_USER"
		printf '  %s\n' "$RERUN_COMMAND"
	else
		printf '\nSSH: NOT hardened yet (see the warning above); re-run this script.\n'
	fi
}

usage() {
	cat <<'EOF'
usage: setup-vps.sh [--config FILE] [--yes]
       setup-vps.sh --check [--config FILE]
  --config FILE  configuration (default: vps.env next to this script)
  --yes          do not ask to confirm the admin login before hardening sshd
  --check        only validate the configuration
EOF
}

main() {
	local config="$SCRIPT_DIR/vps.env" check=0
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
	load_secrets
	derive_values
	setup_admin
	setup_unattended_upgrades
	setup_fail2ban
	setup_firewall
	harden_ssh
	setup_powerdns
	setup_caddy
	setup_journald
	setup_yomi_connect
	setup_deploy_user
	setup_tv_deploy
	print_summary
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
	main "$@"
fi
