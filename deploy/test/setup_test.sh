#!/usr/bin/env bash
# shellcheck disable=SC2030,SC2031 # subshells only read DEPLOY_DIR
# Tests for deploy/setup-vps.sh: vps.env validation and the rendered files.
# Sources the script (main does not run) and never touches the host.
# shellcheck source=deploy/test/lib.sh
source "$(dirname "$0")/lib.sh"
# shellcheck source=deploy/setup-vps.sh
source "$DEPLOY_DIR/setup-vps.sh"

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

ADMIN_KEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJr655MOQI4qusNuXmpu2jZc0s1BmTRJLaqDh0MzCDvQ test-admin"
DEPLOY_KEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDGu5v+kCwogc0AHobHqyNYOB0D0DBT5tZvRzID0TG6C test-deploy"

# Writes a valid vps.env plus any extra lines given as arguments.
write_env() {
	cat >"$WORK/vps.env" <<EOF
ADMIN_USER=alice
ADMIN_SSH_KEY="$ADMIN_KEY"
DEPLOY_SSH_KEY="$DEPLOY_KEY"
VPS_IPV4=203.0.113.10
VPS_IPV6=2001:db8::10
SECONDARY_NS="ns2.he.net ns3.he.net"
SECONDARY_AXFR_IPS="216.218.133.2 2001:470:600::2 198.51.100.0/24"
TSIG_SECRET=c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0
PSL_TXT=https://github.com/publicsuffix/list/pull/1234
TMDB_KEY=abc123
EOF
	local line
	for line in "$@"; do printf '%s\n' "$line" >>"$WORK/vps.env"; done
}

# check_config [extra lines...]: validates in a subshell; sets OUT and RC.
check_config() {
	write_env "$@"
	RC=0
	OUT=$(
		# shellcheck disable=SC1091
		source "$WORK/vps.env"
		validate_config 2>&1
	) || RC=$?
}

# rendered <render function> [extra vps.env lines...]: prints the output.
rendered() {
	local fn=$1
	shift
	write_env "$@"
	(
		# shellcheck disable=SC1091
		source "$WORK/vps.env"
		validate_config >/dev/null 2>&1
		POWERDNS_API_KEY=test-api-key
		derive_values
		"$fn"
	)
}

test_case "the example config has every setting the script reads"
# Settings may be commented out in the example ("# NAME=value") when their default depends on others.
example=$(grep -oE '^(# )?[A-Z_0-9]+=' "$DEPLOY_DIR/vps.env.example" | tr -d '=# ' | sort | tr '\n' ' ')
for v in ADMIN_USER ADMIN_SSH_KEY ADMIN_SUDO DEPLOY_SSH_KEY VPS_IPV4 VPS_IPV6 API_HOST ZONE NS_HOST \
	HOSTMASTER_EMAIL ACME_EMAIL SECONDARY_NS SECONDARY_AXFR_IPS SECONDARY_NOTIFY_IPS TSIG_KEY_NAME \
	TSIG_ALGORITHM TSIG_SECRET AXFR_ALLOW_UNSIGNED_IPS PSL_TXT TMDB_KEY PDNS_SERIES BACKUP_DIR BACKUP_KEEP_DAYS AUTO_REBOOT_TIME; do
	assert_contains "$example" "$v " "vps.env.example variables"
done

test_case "a valid config passes"
check_config
assert_eq 0 "$RC" "exit code"
assert_not_contains "$OUT" "ERROR"

test_case "a minimal config (no secondaries, no deploy key) passes with warnings"
cat >"$WORK/min.env" <<EOF
ADMIN_USER=alice
ADMIN_SSH_KEY="$ADMIN_KEY"
VPS_IPV4=203.0.113.10
EOF
RC=0
OUT=$(bash "$DEPLOY_DIR/setup-vps.sh" --check --config "$WORK/min.env" 2>&1) || RC=$?
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "single name server"
assert_contains "$OUT" "no deploy user"
assert_contains "$OUT" "configuration OK"

test_case "--check fails on an invalid config"
write_env "VPS_IPV4=10.0.0.1"
RC=0
OUT=$(bash "$DEPLOY_DIR/setup-vps.sh" --check --config "$WORK/vps.env" 2>&1) || RC=$?
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "private"

test_case "a missing config file is reported"
RC=0
OUT=$(bash "$DEPLOY_DIR/setup-vps.sh" --check --config "$WORK/nope.env" 2>&1) || RC=$?
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "vps.env.example"

# invalid "<setting line>" "<expected message part>"
invalid() {
	check_config "$1"
	assert_eq 1 "$RC" "exit code for '$1'"
	assert_contains "$OUT" "$2" "errors for '$1'"
}

test_case "invalid settings are rejected with a clear message"
invalid "ADMIN_USER=root" "reserved"
invalid "ADMIN_USER=Alice" "ADMIN_USER must be"
invalid "ADMIN_USER=deploy" "reserved"
invalid 'ADMIN_SSH_KEY="ssh-ed25519 not-base64!"' "ADMIN_SSH_KEY"
invalid 'ADMIN_SSH_KEY=""' "ADMIN_SSH_KEY"
invalid "ADMIN_SUDO=maybe" "ADMIN_SUDO"
invalid "DEPLOY_SSH_KEY=\"$ADMIN_KEY\"" "separate key"
invalid "DEPLOY_SSH_KEY='command=\"x\" $DEPLOY_KEY'" "DEPLOY_SSH_KEY"
invalid "VPS_IPV4=" "VPS_IPV4 must be"
invalid "VPS_IPV4=203.0.113.300" "VPS_IPV4 must be"
invalid "VPS_IPV4=192.168.1.5" "private"
invalid "VPS_IPV6=2001:db8::zz" "VPS_IPV6"
invalid "API_HOST=Connect.Yomi.Watch" "API_HOST"
invalid "NS_HOST=ns1.s.yomi.watch" "NS_HOST must be outside ZONE"
invalid "HOSTMASTER_EMAIL=host.master@yomi.watch" "HOSTMASTER_EMAIL"
invalid "ACME_EMAIL=not-an-email" "ACME_EMAIL"
invalid 'SECONDARY_NS="ns2.he.net bad_name"' "SECONDARY_NS: 'bad_name'"
invalid 'SECONDARY_AXFR_IPS="1.2.3.4/40"' "SECONDARY_AXFR_IPS"
invalid 'SECONDARY_AXFR_IPS=""' "SECONDARY_AXFR_IPS is empty"
invalid 'SECONDARY_NOTIFY_IPS="1.2.3.0/24"' "SECONDARY_NOTIFY_IPS"
invalid "TSIG_ALGORITHM=hmac-md5" "TSIG_ALGORITHM"
invalid "TSIG_SECRET=not*base64" "TSIG_SECRET"
invalid "TSIG_KEY_NAME=Bad_Key" "TSIG_KEY_NAME"
invalid "PSL_TXT='has \"quotes\"'" "PSL_TXT"
invalid "TMDB_KEY='a b'" "TMDB_KEY"
invalid "PDNS_SERIES=47" "PDNS_SERIES"
invalid "BACKUP_DIR=relative/path" "BACKUP_DIR"
invalid "BACKUP_KEEP_DAYS=0" "BACKUP_KEEP_DAYS"
invalid "AUTO_REBOOT_TIME=25:00" "AUTO_REBOOT_TIME"
invalid 'AXFR_ALLOW_UNSIGNED_IPS="nope"' "AXFR_ALLOW_UNSIGNED_IPS"

test_case "all problems are reported at once"
check_config "ADMIN_USER=root" "VPS_IPV4=nope" "AUTO_REBOOT_TIME=x"
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "ADMIN_USER"
assert_contains "$OUT" "VPS_IPV4"
assert_contains "$OUT" "AUTO_REBOOT_TIME"

test_case "NOTIFY targets default to the plain AXFR addresses (no CIDRs)"
out=$(
	write_env
	# shellcheck disable=SC1091
	source "$WORK/vps.env"
	validate_config >/dev/null 2>&1
	echo "$SECONDARY_NOTIFY_IPS"
)
assert_eq "216.218.133.2 2001:470:600::2" "$out" "SECONDARY_NOTIFY_IPS"

test_case "PowerDNS config with secondaries"
conf=$(rendered render_pdns_conf)
assert_contains "$conf" "launch=gsqlite3"
assert_contains "$conf" "gsqlite3-database=/var/lib/powerdns/pdns.sqlite3"
assert_contains "$conf" "local-address=127.0.0.1, 203.0.113.10, ::1, 2001:db8::10"
assert_contains "$conf" "api=yes"
assert_contains "$conf" "api-key=test-api-key"
assert_contains "$conf" "webserver-address=127.0.0.1"
assert_contains "$conf" "webserver-port=8081"
assert_contains "$conf" "webserver-allow-from=127.0.0.1,::1"
assert_contains "$conf" $'\nprimary=yes'
assert_contains "$conf" "disable-axfr=no"
# TSIG is configured, so no address may transfer without it.
assert_contains "$conf" "allow-axfr-ips="$'\n'
assert_not_contains "$conf" "allow-axfr-ips=216"
assert_contains "$conf" "also-notify=216.218.133.2,2001:470:600::2"
assert_contains "$conf" "default-soa-content=ns1.yomi.watch. hostmaster.yomi.watch. 0 10800 3600 604800 60"
assert_not_contains "$conf" "@"

test_case "unsigned AXFR only for explicitly listed addresses"
conf=$(rendered render_pdns_conf 'AXFR_ALLOW_UNSIGNED_IPS="198.51.100.7 2001:db8::7"')
assert_contains "$conf" "allow-axfr-ips=198.51.100.7,2001:db8::7"$'\n'
assert_contains "$conf" "disable-axfr=no"
check_config 'AXFR_ALLOW_UNSIGNED_IPS="198.51.100.7"'
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "without TSIG"

test_case "PowerDNS config without secondaries and IPv6, older 'master' key"
conf=$(rendered render_pdns_conf 'SECONDARY_NS=""' 'SECONDARY_AXFR_IPS=""' 'VPS_IPV6=' 'PRIMARY_SETTING=master')
assert_contains "$conf" "local-address=127.0.0.1, 203.0.113.10"$'\n'
assert_contains "$conf" $'\nmaster=yes'
assert_contains "$conf" "disable-axfr=yes"
assert_contains "$conf" "allow-axfr-ips="$'\n'
assert_contains "$conf" "also-notify="$'\n'

test_case "Caddyfile"
caddy=$(rendered render_caddyfile)
assert_contains "$caddy" "connect.yomi.watch {"
assert_contains "$caddy" "reverse_proxy 127.0.0.1:8080"
assert_contains "$caddy" "encode zstd gzip"
assert_contains "$caddy" "Strict-Transport-Security"
assert_contains "$caddy" "# no ACME_EMAIL configured"
assert_contains "$caddy" "log_skip @pair_poll"
caddy=$(rendered render_caddyfile "ACME_EMAIL=ops@yomi.watch" "API_HOST=api.example.org")
assert_contains "$caddy" "email ops@yomi.watch"
assert_contains "$caddy" "api.example.org {"

test_case "yomi-connect env file matches the shared contract"
env=$(rendered render_env)
for line in YOMI_CONNECT_ADDR=127.0.0.1:8080 YOMI_CONNECT_DB=/var/lib/yomi-connect/yomi-connect.db \
	YOMI_CONNECT_ZONE=s.yomi.watch YOMI_CONNECT_TRUSTED_PROXIES=127.0.0.1/32,::1/128 \
	"YOMI_CONNECT_ORIGINS=*" YOMI_DNS=powerdns POWERDNS_URL=http://127.0.0.1:8081 \
	POWERDNS_API_KEY=test-api-key POWERDNS_SERVER_ID=localhost TMDB_KEY=abc123; do
	grep -qxF "$line" <<<"$env" || fail_test "env file lacks the line $line"
done

test_case "unattended-upgrades config"
uu=$(rendered render_unattended "AUTO_REBOOT_TIME=04:30")
assert_contains "$uu" 'Automatic-Reboot "true"'
assert_contains "$uu" 'Automatic-Reboot-Time "04:30"'
assert_contains "$uu" '"origin=PowerDNS";'
uu=$(rendered render_unattended "AUTO_REBOOT_TIME=")
assert_contains "$uu" 'Automatic-Reboot "false"'

# reboot_time [extra vps.env lines...]: AUTO_REBOOT_TIME after validation.
reboot_time() {
	write_env "$@"
	(
		# shellcheck disable=SC1091
		source "$WORK/vps.env"
		validate_config >/dev/null 2>&1
		echo "$AUTO_REBOOT_TIME"
	)
}

test_case "automatic reboots default to 04:30 only with a secondary"
assert_eq 04:30 "$(reboot_time)" "with secondaries, unset"
assert_eq "" "$(reboot_time 'SECONDARY_NS=""' 'SECONDARY_AXFR_IPS=""')" "without secondaries, unset"
assert_eq "" "$(reboot_time 'AUTO_REBOOT_TIME=')" "explicitly empty"
check_config 'SECONDARY_NS=""' 'SECONDARY_AXFR_IPS=""' 'AUTO_REBOOT_TIME=05:00'
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "every reboot takes DNS for all servers offline"

test_case "deploy user: forced command and sudoers"
ak=$(rendered render_deploy_authorized_keys)
assert_contains "$ak" "restrict,command=\"sudo -n /usr/local/sbin/yomi-connect-activate\" $DEPLOY_KEY"
sudoers=$(rendered render_deploy_sudoers)
assert_contains "$sudoers" 'deploy ALL=(root) NOPASSWD: /usr/local/sbin/yomi-connect-activate ""'
admin_sudoers=$(rendered render_admin_sudoers)
assert_contains "$admin_sudoers" "alice ALL=(ALL:ALL) NOPASSWD: ALL"
if command -v visudo >/dev/null 2>&1; then
	for content in "$sudoers" "$admin_sudoers"; do
		printf '%s\n' "$content" >"$WORK/sudoers"
		visudo -cqf "$WORK/sudoers" || fail_test "visudo rejects: $content"
	done
else
	echo "  (visudo not installed; sudoers syntax not checked)"
fi

test_case "NS records and SOA contact"
out=$(
	write_env
	# shellcheck disable=SC1091
	source "$WORK/vps.env"
	validate_config >/dev/null 2>&1
	derive_values
	echo "$NS_RECORDS|$SOA_RNAME"
)
assert_eq "ns1.yomi.watch. ns2.he.net. ns3.he.net.|hostmaster.yomi.watch." "$out" "NS records|SOA rname"

test_case "render_template refuses unknown placeholders and keeps special characters"
printf 'a=@ONE@ b=@TWO@\n' >"$WORK/t.tmpl"
out=$(ONE='x&y\1' TWO=2 render_template "$WORK/t.tmpl" ONE TWO)
assert_eq 'a=x&y\1 b=2' "$out" "rendered"
RC=0
out=$( (ONE=1 render_template "$WORK/t.tmpl" ONE) 2>&1) || RC=$?
assert_eq 1 "$RC" "exit code"
assert_contains "$out" "@TWO@"

test_case "apt keys must contain exactly the expected key"
one=$'pub:-:4096:1:155B6D79CA56EA34:1459530465:::-:::scESC::::::23::0:\nfpr:::::::::65760C51EDEA2017CEA2CA15155B6D79CA56EA34:\nuid:-::::1459530465::5DC4::Caddy Web Server <contact@caddyserver.com>::::::::::0:\nsub:-:4096:1:5884A18B779C85D1:1459530465::::::e::::::23:\nfpr:::::::::15136FB52CCAE0C37FD951B45884A18B779C85D1:'
check_key_listing 65760C51EDEA2017CEA2CA15155B6D79CA56EA34 <<<"$one" || fail_test "the right key is rejected"
if check_key_listing 9FAAA5577E8FCF62093D036C1B0C6205FD380FBB <<<"$one"; then fail_test "a wrong key is accepted"; fi
if check_key_listing 15136FB52CCAE0C37FD951B45884A18B779C85D1 <<<"$one"; then fail_test "a subkey fingerprint is accepted"; fi
two="$one"$'\npub:-:2048:1:AAAA:1::::::sc:\nfpr:::::::::1111111111111111111111111111111111111111:'
if check_key_listing 65760C51EDEA2017CEA2CA15155B6D79CA56EA34 <<<"$two"; then fail_test "a file with an extra key is accepted"; fi
if check_key_listing 65760C51EDEA2017CEA2CA15155B6D79CA56EA34 <<<""; then fail_test "an empty listing is accepted"; fi

test_case "admin login check command depends on the sudo mode"
out=$(ADMIN_USER=alice VPS_IPV4=203.0.113.10 ADMIN_SUDO=nopasswd admin_check_command)
assert_eq "ssh alice@203.0.113.10 sudo -n true && echo OK" "$out" "nopasswd"
out=$(ADMIN_USER=alice VPS_IPV4=203.0.113.10 ADMIN_SUDO=password admin_check_command)
assert_eq "ssh -t alice@203.0.113.10 'sudo -v && echo OK'" "$out" "password"

test_case "the current SSH session port is found, also under sudo"
assert_eq 2222 "$(SSH_CONNECTION="198.51.100.1 50000 203.0.113.10 2222" session_ssh_port)" "from SSH_CONNECTION"
# sudo drops SSH_CONNECTION; it is then read from an ancestor process (sudo
# itself stays the parent; "; true" keeps the outer bash from exec-ing).
# shellcheck disable=SC2016
out=$(SSH_CONNECTION="198.51.100.1 50000 203.0.113.10 2200" \
	bash -c 'env -u SSH_CONNECTION bash -c "source \"\$1\"; session_ssh_port" _ "$1"; true' _ "$DEPLOY_DIR/setup-vps.sh")
assert_eq 2200 "$out" "from a parent process"
# shellcheck disable=SC2016 # $1 is expanded by the inner bash
assert_eq "" "$(env -u SSH_CONNECTION bash -c 'source "$1"; session_ssh_port' _ "$DEPLOY_DIR/setup-vps.sh")" "no SSH session"

test_case "write_file only rewrites changed content"
me="$(id -un):$(id -gn)"
write_file "$WORK/out/file" 0640 "$me" <<<one >/dev/null
assert_eq 1 "$WROTE" "first write"
assert_eq 640 "$(stat -c %a "$WORK/out/file")" "mode"
write_file "$WORK/out/file" 0640 "$me" <<<one >/dev/null
assert_eq 0 "$WROTE" "same content"
write_file "$WORK/out/file" 0640 "$me" <<<two >/dev/null
assert_eq 1 "$WROTE" "changed content"
assert_eq two "$(cat "$WORK/out/file")" "content"

test_case "static files are present for every unit and template the script installs"
for f in yomi-connect.service yomi-connect-backup.service yomi-connect-backup.timer \
	yomi-connect-watchdog.service yomi-connect-watchdog.timer sshd-hardening.conf \
	fail2ban-yomi.local powerdns.pref pdns.conf.tmpl Caddyfile.tmpl unattended-upgrades.conf.tmpl; do
	assert_file_exists "$DEPLOY_DIR/files/$f"
done
if command -v systemd-analyze >/dev/null 2>&1 && [[ -d /run/systemd/system ]]; then
	systemd-analyze verify "$DEPLOY_DIR"/files/*.service "$DEPLOY_DIR"/files/*.timer 2>&1 | grep -v 'not executable\|No such file' || true
fi

finish
