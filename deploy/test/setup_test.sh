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
# Fresh keys for the other roles (ssh-keygen validates every key).
newkey() { ssh-keygen -q -t ed25519 -N '' -C "$1" -f "$WORK/$1" && cut -d' ' -f1-3 "$WORK/$1.pub"; }
MANUAL_KEY=$(newkey test-manual)
SIGN_OWNER=$(newkey release-owner)
SIGN_CI=$(newkey release-ci)
TV_DEPLOY=$(newkey yomi-tv-deploy)
TV_MANUAL=$(newkey yomi-tv-manual-deploy)
TV_SIGN_CI=$(newkey yomi-tv-release-ci)
AGE_KEY=age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p

# Writes a valid vps.env plus any extra lines given as arguments.
write_env() {
	cat >"$WORK/vps.env" <<EOF
ADMIN_USER=alice
ADMIN_SSH_KEY="$ADMIN_KEY"
DEPLOY_SSH_KEY="$DEPLOY_KEY"
DEPLOY_PUBKEYS="$MANUAL_KEY"
RELEASE_SIGNING_PUBKEYS="$SIGN_OWNER
  $SIGN_CI
"
BACKUP_AGE_RECIPIENTS=$AGE_KEY
VPS_IPV4=203.0.113.10
VPS_IPV6=2001:db8::10
SECONDARY_NS="ns2.he.net ns3.he.net"
SECONDARY_AXFR_IPS="216.218.133.2 2001:470:600::2 198.51.100.0/24"
TSIG_SECRET=c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0
PSL_TXT=https://github.com/publicsuffix/list/pull/1234
TMDB_KEY=abc123
TV_DEPLOY_PUBKEYS="$TV_DEPLOY
$TV_MANUAL"
TV_RELEASE_SIGNING_PUBKEYS="$SIGN_OWNER
$TV_SIGN_CI"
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
		# shellcheck disable=SC2016 # literal hashes
		POWERDNS_API_KEY_HASH='$scrypt$ln=10,p=1,r=8$c2FsdA==$aGFzaA=='
		# shellcheck disable=SC2016
		PDNS_WEBSERVER_PASSWORD_HASH='$scrypt$ln=10,p=1,r=8$d2Vi$cHc='
		derive_values
		"$fn"
	)
}

test_case "the example config has every setting the script reads"
# Settings may be commented out in the example ("# NAME=value") when their default depends on others.
example=$(grep -oE '^(# )?[A-Z_0-9]+=' "$DEPLOY_DIR/vps.env.example" | tr -d '=# ' | sort | tr '\n' ' ')
for v in ADMIN_USER ADMIN_SSH_KEY ADMIN_SUDO DEPLOY_SSH_KEY VPS_IPV4 VPS_IPV6 API_HOST ZONE NS_HOST \
	HOSTMASTER_EMAIL ACME_EMAIL SECONDARY_NS SECONDARY_AXFR_IPS SECONDARY_NOTIFY_IPS TSIG_KEY_NAME \
	TSIG_ALGORITHM TSIG_SECRET AXFR_ALLOW_UNSIGNED_IPS PSL_TXT TMDB_KEY PDNS_SERIES BACKUP_DIR BACKUP_KEEP_DAYS AUTO_REBOOT_TIME \
	DEPLOY_PUBKEYS RELEASE_SIGNING_PUBKEYS BACKUP_AGE_RECIPIENTS DNS_RATELIMIT_QPS TV_APP_HOST \
	TV_DEPLOY_PUBKEYS TV_RELEASE_SIGNING_PUBKEYS; do
	assert_contains "$example" "$v " "vps.env.example variables"
done

test_case "a valid config passes"
check_config
assert_eq 0 "$RC" "exit code"
assert_not_contains "$OUT" "ERROR"

test_case "a minimal config (no secondaries, no deploy key, no backup encryption) passes with warnings"
cat >"$WORK/min.env" <<EOF
ADMIN_USER=alice
ADMIN_SSH_KEY="$ADMIN_KEY"
RELEASE_SIGNING_PUBKEYS="$SIGN_OWNER"
VPS_IPV4=203.0.113.10
EOF
chmod 600 "$WORK/min.env"
RC=0
OUT=$(bash "$DEPLOY_DIR/setup-vps.sh" --check --config "$WORK/min.env" 2>&1) || RC=$?
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "single name server"
assert_contains "$OUT" "no deploy user"
assert_contains "$OUT" "backups are stored UNENCRYPTED"
assert_contains "$OUT" "configuration OK"
assert_not_contains "$OUT" "readable or writable by group"

test_case "a config without release signing keys is refused"
cat >"$WORK/nosign.env" <<EOF
ADMIN_USER=alice
ADMIN_SSH_KEY="$ADMIN_KEY"
VPS_IPV4=203.0.113.10
EOF
RC=0
OUT=$(bash "$DEPLOY_DIR/setup-vps.sh" --check --config "$WORK/nosign.env" 2>&1) || RC=$?
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "RELEASE_SIGNING_PUBKEYS is required"

test_case "a group/world-readable vps.env is made private"
chmod 644 "$WORK/min.env"
OUT=$(bash "$DEPLOY_DIR/setup-vps.sh" --check --config "$WORK/min.env" 2>&1) || true
assert_contains "$OUT" "readable or writable by group/others (mode 644)"
assert_eq 600 "$(stat -c %a "$WORK/min.env")" "mode after the check"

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

# invalid <vps.env line>... <message part>
invalid() {
	local want=${!#} lines=("${@:1:$#-1}")
	check_config "${lines[@]}"
	assert_eq 1 "$RC" "exit code for '${lines[*]}'"
	assert_contains "$OUT" "$want" "errors for '${lines[*]}'"
}

test_case "invalid settings are rejected with a clear message"
invalid "ADMIN_USER=root" "reserved"
invalid "ADMIN_USER=Alice" "ADMIN_USER must be"
invalid "ADMIN_USER=deploy" "reserved"
invalid "ADMIN_USER=deploy-tv" "reserved"
invalid 'ADMIN_SSH_KEY="ssh-ed25519 not-base64!"' "ADMIN_SSH_KEY"
invalid 'ADMIN_SSH_KEY=""' "ADMIN_SSH_KEY"
invalid "ADMIN_SUDO=maybe" "ADMIN_SUDO"
invalid "DEPLOY_SSH_KEY=\"$ADMIN_KEY\"" "separate key"
invalid "DEPLOY_SSH_KEY='command=\"x\" $DEPLOY_KEY'" "DEPLOY_SSH_KEY"
invalid "DEPLOY_PUBKEYS=\"$ADMIN_KEY\"" "separate keys"
invalid "DEPLOY_PUBKEYS=\"$DEPLOY_KEY\"" "listed twice"
invalid "DEPLOY_PUBKEYS=\"$MANUAL_KEY"$'\n'"ssh-ed25519 nope\"" "DEPLOY_SSH_KEY/DEPLOY_PUBKEYS: 'ssh-ed25519 nope"
invalid "RELEASE_SIGNING_PUBKEYS=\"$DEPLOY_KEY\"" "signing keys must be separate"
invalid "RELEASE_SIGNING_PUBKEYS=\"$ADMIN_KEY\"" "must not contain ADMIN_SSH_KEY"
invalid "RELEASE_SIGNING_PUBKEYS=\"$SIGN_OWNER"$'\n'"$SIGN_OWNER\"" "listed twice"
invalid "RELEASE_SIGNING_PUBKEYS='restrict $SIGN_CI'" "RELEASE_SIGNING_PUBKEYS: 'restrict"
invalid "BACKUP_AGE_RECIPIENTS=age1nope" "BACKUP_AGE_RECIPIENTS"
invalid "BACKUP_AGE_RECIPIENTS='$AGE_KEY ssh-ed25519'" "BACKUP_AGE_RECIPIENTS: 'ssh-ed25519'"
invalid "DNS_RATELIMIT_QPS=fast" "DNS_RATELIMIT_QPS"
invalid "VPS_IPV4=" "VPS_IPV4 must be"
invalid "VPS_IPV4=203.0.113.300" "VPS_IPV4 must be"
invalid "VPS_IPV4=192.168.1.5" "private"
invalid "VPS_IPV6=2001:db8::zz" "VPS_IPV6"
invalid "API_HOST=Connect.Yomi.Watch" "API_HOST"
invalid "NS_HOST=ns1.s.yomi.watch" "NS_HOST must be outside ZONE"
invalid "HOSTMASTER_EMAIL=host.master@yomi.watch" "HOSTMASTER_EMAIL"
invalid "ACME_EMAIL=not-an-email" "ACME_EMAIL"
invalid "TV_APP_HOST=TV-App.yomi.watch" "TV_APP_HOST must be a lowercase DNS name"
invalid "TV_APP_HOST=https://tv-app.yomi.watch" "TV_APP_HOST must be a lowercase DNS name"
invalid "TV_APP_HOST=connect.yomi.watch" "TV_APP_HOST must differ"
invalid "TV_APP_HOST=ns1.yomi.watch" "TV_APP_HOST must differ"
invalid "TV_APP_HOST=tv.s.yomi.watch" "TV_APP_HOST must be outside ZONE"
TV=TV_APP_HOST=tv-app.yomi.watch
invalid "$TV" 'TV_DEPLOY_PUBKEYS=' "TV_DEPLOY_PUBKEYS is required with TV_APP_HOST"
invalid "$TV" 'TV_RELEASE_SIGNING_PUBKEYS=' "TV_RELEASE_SIGNING_PUBKEYS is required with TV_APP_HOST"
invalid "$TV" "TV_DEPLOY_PUBKEYS=\"$ADMIN_KEY\"" "TV_DEPLOY_PUBKEYS must be separate keys, not ADMIN_SSH_KEY"
invalid "$TV" "TV_DEPLOY_PUBKEYS=\"$MANUAL_KEY\"" "is also a Connect deploy key"
invalid "$TV" "TV_DEPLOY_PUBKEYS=\"$DEPLOY_KEY\"" "is also a Connect deploy key"
invalid "$TV" "TV_DEPLOY_PUBKEYS=\"$TV_DEPLOY"$'\n'"$TV_DEPLOY\"" "TV_DEPLOY_PUBKEYS: the key"
invalid "$TV" "TV_DEPLOY_PUBKEYS=\"$SIGN_CI\"" "is also a release signing key"
invalid "$TV" "TV_DEPLOY_PUBKEYS=\"$TV_SIGN_CI\"" "TV_RELEASE_SIGNING_PUBKEYS: '"
invalid "$TV" "TV_DEPLOY_PUBKEYS='restrict $TV_DEPLOY'" "TV_DEPLOY_PUBKEYS: 'restrict"
invalid "$TV" "TV_RELEASE_SIGNING_PUBKEYS=\"$ADMIN_KEY\"" "TV_RELEASE_SIGNING_PUBKEYS must not contain ADMIN_SSH_KEY"
invalid "$TV" "TV_RELEASE_SIGNING_PUBKEYS=\"$DEPLOY_KEY\"" "TV_RELEASE_SIGNING_PUBKEYS: '"
invalid "$TV" "TV_RELEASE_SIGNING_PUBKEYS=\"$TV_MANUAL\"" "signing keys must be separate keys"
invalid "$TV" "TV_RELEASE_SIGNING_PUBKEYS=\"$TV_SIGN_CI"$'\n'"$TV_SIGN_CI\"" "listed twice"
invalid "$TV" "TV_RELEASE_SIGNING_PUBKEYS=\"$TV_SIGN_CI"$'\n'"$(cut -d' ' -f1,2 <<<"$SIGN_CI") yomi-tv-release-ci\"" "two keys have the comment 'yomi-tv-release-ci'"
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
# shellcheck disable=SC2016 # literal hashes
assert_contains "$conf" 'api-key=$scrypt$ln=10,p=1,r=8$c2FsdA==$aGFzaA=='$'\n'
# shellcheck disable=SC2016
assert_contains "$conf" 'webserver-password=$scrypt$ln=10,p=1,r=8$d2Vi$cHc='$'\n'
assert_not_contains "$conf" "test-api-key" "PowerDNS config (plaintext API key)"
assert_contains "$conf" "max-tcp-connections=512"
assert_contains "$conf" "max-tcp-connections-per-client=4"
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
assert_not_contains "$(grep -v scrypt <<<"$conf")" "@"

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
assert_contains "$caddy" "admin unix//run/caddy/admin.sock"
assert_contains "$caddy" "log_skip @pair_token"
assert_contains "$caddy" "path /v1/pair/*"
assert_not_contains "$caddy" "method GET" "Caddyfile (pair tokens skipped for every method)"
assert_contains "$caddy" "respond /healthz 404"
dropin=$(render_caddy_dropin)
assert_contains "$dropin" "RuntimeDirectory=caddy"
caddy=$(rendered render_caddyfile "ACME_EMAIL=ops@yomi.watch" "API_HOST=api.example.org")
assert_contains "$caddy" "email ops@yomi.watch"
assert_contains "$caddy" "api.example.org {"

# The Connect site alone, as render_caddyfile rendered it before TV_APP_HOST.
connect_site() { render_template "$FILES/Caddyfile.tmpl" CADDY_EMAIL_LINE CADDY_ADMIN_SOCKET API_HOST; }

test_case "Caddyfile without TV_APP_HOST is exactly the Connect site"
plain=$(rendered connect_site)
assert_eq "$plain" "$(rendered render_caddyfile)" "Caddyfile without TV_APP_HOST"
assert_eq "$plain" "$(rendered render_caddyfile "TV_APP_HOST=")" "Caddyfile with an empty TV_APP_HOST"
assert_not_contains "$plain" "file_server"
assert_not_contains "$plain" "yomi-tv"
check_config "TV_APP_HOST="
assert_eq 0 "$RC" "exit code with an empty TV_APP_HOST"

test_case "Caddyfile with TV_APP_HOST adds a static site for the TV app"
check_config "TV_APP_HOST=tv-app.yomi.watch."
assert_eq 0 "$RC" "exit code"
caddy=$(rendered render_caddyfile "TV_APP_HOST=tv-app.yomi.watch.")
[[ $caddy == "$plain"$'\n'* ]] || fail_test "the Connect site does not come first, unchanged"
tv=${caddy#"$plain"}
assert_contains "$tv" $'\ntv-app.yomi.watch {\n'
assert_contains "$tv" "root * /var/www/yomi-tv/current"
assert_contains "$tv" "encode zstd gzip"
assert_contains "$tv" 'Strict-Transport-Security "max-age=31536000"'
assert_contains "$tv" 'X-Content-Type-Options "nosniff"'
assert_contains "$tv" "format json"
assert_contains "$tv" "@entry path / /index.html"$'\n\t'"header @entry Cache-Control \"no-cache\""
assert_contains "$tv" "path /assets/*"
assert_contains "$tv" 'header @hashed Cache-Control "public, max-age=31536000, immutable"'
assert_contains "$tv" $'\tfile_server\n'
for no in "Content-Security-Policy \"" "X-Frame-Options \"" try_files reverse_proxy; do
	assert_not_contains "$tv" "$no" "TV app site"
done
[[ ! $caddy =~ @[A-Z_]+@ ]] || fail_test "Caddyfile has an unreplaced placeholder ${BASH_REMATCH[0]}"
# Syntax check with a real Caddy that is recent enough for the Connect site
# (log_skip needs 2.8+; Debian's own package is older; smoke_container.sh
# checks with Caddy's repository).
printf '%s\n' "$plain" >"$WORK/Caddyfile"
if command -v caddy >/dev/null 2>&1 && caddy adapt --adapter caddyfile --config "$WORK/Caddyfile" >/dev/null 2>&1; then
	for variant in "TV_APP_HOST=tv-app.yomi.watch" "ACME_EMAIL=ops@yomi.watch"$'\n'"TV_APP_HOST=tv.example.org"; do
		rendered render_caddyfile "$variant" >"$WORK/Caddyfile"
		caddy adapt --adapter caddyfile --config "$WORK/Caddyfile" >/dev/null 2>"$WORK/caddy.err" ||
			fail_test "caddy adapt rejects the Caddyfile ($variant): $(cat "$WORK/caddy.err")"
	done
else
	echo "  (no Caddy 2.8+ here; Caddyfile syntax not checked)"
fi

test_case "yomi-connect env file matches the shared contract"
env=$(rendered render_env)
for line in YOMI_CONNECT_ADDR=127.0.0.1:8080 YOMI_CONNECT_DB=/var/lib/yomi-connect/yomi-connect.db \
	YOMI_CONNECT_ZONE=s.yomi.watch YOMI_CONNECT_TRUSTED_PROXIES=127.0.0.1/32,::1/128 \
	"YOMI_CONNECT_ORIGINS=*" YOMI_DNS=powerdns POWERDNS_URL=http://127.0.0.1:8081 \
	POWERDNS_API_KEY=test-api-key POWERDNS_SERVER_ID=localhost TMDB_KEY=abc123; do
	grep -qxF "$line" <<<"$env" || fail_test "env file lacks the line $line"
done

test_case "yomi-connect unit: listen port only, no private networks with PowerDNS"
unit=$(rendered render_service)
assert_contains "$unit" "SocketBindAllow=tcp:8080"$'\n'"SocketBindDeny=any"
assert_contains "$unit" "IPAddressAllow=localhost"$'\n'"IPAddressDeny=link-local multicast 0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 172.16.0.0/12 192.168.0.0/16 fc00::/7"
# The public-address checks dial servers on the internet.
assert_not_contains "$unit" "IPAddressDeny=any" "yomi-connect.service with PowerDNS"
for d in PrivateUsers=yes PrivateIPC=yes "SystemCallFilter=@system-service" "SystemCallFilter=~@privileged @resources" SystemCallErrorNumber=EPERM; do
	assert_contains "$unit" "$d"$'\n' "yomi-connect.service"
done
unit=$(rendered render_service DNS_PROVIDER=cloudflare)
assert_not_contains "$unit" "IPAddressDeny" "yomi-connect.service with a remote DNS API"
[[ ! $unit =~ @[A-Z_]+@ ]] || fail_test "yomi-connect.service has an unreplaced placeholder ${BASH_REMATCH[0]}"

test_case "backup unit can write only BACKUP_DIR and the database directories"
unit=$(rendered render_backup_service "BACKUP_DIR=/srv/yomi-backups")
assert_contains "$unit" "ReadWritePaths=/srv/yomi-backups -/var/lib/yomi-connect -/var/lib/powerdns"
assert_contains "$unit" "ProtectSystem=strict"
assert_contains "$unit" "CAP_SETUID CAP_SETGID" "backup capabilities (runuser)"
wd=$(cat "$DEPLOY_DIR/files/yomi-connect-watchdog.service")
assert_contains "$wd" "IPAddressAllow=localhost"
assert_contains "$wd" "ProtectSystem=strict"
assert_contains "$(rendered render_ops_env)" "BACKUP_AGE_RECIPIENTS_FILE=/etc/yomi-connect/backup-recipients"
assert_eq "# Managed by yomi-connect setup-vps.sh (BACKUP_AGE_RECIPIENTS)"$'\n'"$AGE_KEY" "$(rendered render_backup_recipients)" "backup recipients"

test_case "release signers file: every key, with the namespace and its comment as principal"
signers=$(rendered render_release_signers)
assert_contains "$signers" "release-owner namespaces=\"yomi-connect-release\" $(cut -d' ' -f1,2 <<<"$SIGN_OWNER")"$'\n'
assert_contains "$signers" "release-ci namespaces=\"yomi-connect-release\" $(cut -d' ' -f1,2 <<<"$SIGN_CI")"
assert_eq 2 "$(grep -c '^release-' <<<"$signers")" "signer lines"
# The file must work with ssh-keygen -Y verify.
printf 'payload\n' >"$WORK/payload"
ssh-keygen -q -Y sign -f "$WORK/release-ci" -n yomi-connect-release "$WORK/payload" >/dev/null 2>&1
printf '%s\n' "$signers" >"$WORK/signers"
ssh-keygen -Y verify -f "$WORK/signers" -I release-ci -n yomi-connect-release -s "$WORK/payload.sig" <"$WORK/payload" >/dev/null 2>&1 ||
	fail_test "ssh-keygen -Y verify rejects a signature with the rendered signers file"
out=$(rendered render_release_signers "RELEASE_SIGNING_PUBKEYS=\"$(cut -d' ' -f1,2 <<<"$SIGN_CI")\"")
assert_contains "$out" "signer-1 namespaces=" "principal of a key without a comment"

test_case "sshd: only the admin and deploy may log in"
assert_contains "$(rendered render_sshd)" $'\nAllowUsers alice deploy\n'
assert_contains "$(rendered render_sshd 'DEPLOY_SSH_KEY=' 'DEPLOY_PUBKEYS=')" $'\nAllowUsers alice\n'

test_case "journald keeps logs for 30 days"
assert_contains "$(render_journald_dropin)" "MaxRetentionSec=30day"

# A trimmed Debian /etc/ufw/before.rules.
cat >"$WORK/before.rules" <<'EOF'
*filter
:ufw-before-input - [0:0]
:ufw-before-output - [0:0]
:ufw-before-forward - [0:0]
:ufw-not-local - [0:0]
# End required lines

# allow all on loopback
-A ufw-before-input -i lo -j ACCEPT
COMMIT
EOF

test_case "DNS rate limit: inserted once after the required lines, secondaries exempt"
ratelimit4() { render_dns_ratelimit 4; }
ratelimit6() { render_dns_ratelimit 6; }
rendered ratelimit4 >"$WORK/block4"
rendered ratelimit6 >"$WORK/block6"
b4=$(cat "$WORK/block4")
assert_contains "$b4" "-A ufw-before-input ! -i lo -p udp --dport 53 -j yomi-dns-limit"
assert_contains "$b4" "-A ufw-before-input ! -i lo -p tcp --dport 53 --syn -j yomi-dns-limit"
assert_contains "$b4" "-A yomi-dns-limit -s 216.218.133.2 -j RETURN"
assert_contains "$b4" "-A yomi-dns-limit -s 198.51.100.0/24 -j RETURN"
assert_not_contains "$b4" "2001:470" "IPv4 block"
assert_contains "$b4" "--hashlimit-above 50/second --hashlimit-burst 100 --hashlimit-name yomi-dns-udp -j DROP"
assert_contains "$b4" "--hashlimit-above 10/second --hashlimit-burst 20 --hashlimit-name yomi-dns-tcp -j DROP"
b6=$(cat "$WORK/block6")
assert_contains "$b6" "-A yomi-dns-limit -s 2001:470:600::2 -j RETURN"
assert_contains "$b6" "--hashlimit-srcmask 64"
assert_contains "$b6" "-A ufw6-before-input ! -i lo -p udp --dport 53 -j yomi-dns-limit"
assert_not_contains "$b6" "216.218" "IPv6 block"
once=$(with_block "$WORK/before.rules" "$WORK/block4")
printf '%s\n' "$once" >"$WORK/before.once"
twice=$(with_block "$WORK/before.once" "$WORK/block4")
assert_eq "$once" "$twice" "re-applying the block"
assert_eq 1 "$(grep -c '^# BEGIN yomi-connect' <<<"$twice")" "blocks"
assert_eq "# End required lines" "$(grep -B1 -m1 '^# BEGIN yomi-connect' <<<"$once" | head -n 1)" "line before the block"
: >"$WORK/empty-block"
assert_eq "$(cat "$WORK/before.rules")" "$(with_block "$WORK/before.once" "$WORK/empty-block")" "removing the block"
printf '*filter\nCOMMIT\n' >"$WORK/nomarker.rules"
if with_block "$WORK/nomarker.rules" "$WORK/block4" >/dev/null; then fail_test "a file without the marker is accepted"; fi
# Syntax check with the real tools where they can run (root with NET_ADMIN,
# as in deploy/test/run.sh's container).
if command -v iptables-restore >/dev/null 2>&1 && iptables -n -L >/dev/null 2>&1; then
	iptables-restore --test <<<"$once" || fail_test "iptables-restore rejects the IPv4 rules"
	sed 's/ufw-before/ufw6-before/; s/ufw-not-local/ufw6-not-local/' "$WORK/before.rules" >"$WORK/before6.rules"
	ip6tables-restore --test <<<"$(with_block "$WORK/before6.rules" "$WORK/block6")" || fail_test "ip6tables-restore rejects the IPv6 rules"
else
	echo "  (iptables not usable here; rules not syntax-checked)"
fi

test_case "the origins of the PowerDNS and Caddy repositories are read from apt-cache policy"
policy=' 500 https://repo.powerdns.com/debian bookworm-auth-49/main arm64 Packages
     release o=PowerDNS,n=bookworm-auth-49,l=PowerDNS,c=main,b=arm64
     origin repo.powerdns.com
 500 https://dl.cloudsmith.io/public/caddy/stable/deb/debian any-version/main arm64 Packages
     release o=cloudsmith/caddy/stable,a=any-version,n=any-version,l=caddy-stable,c=main,b=arm64
     origin dl.cloudsmith.io'
assert_eq PowerDNS "$(apt_origin_of repo.powerdns.com/debian <<<"$policy")" "PowerDNS origin"
assert_eq cloudsmith/caddy/stable "$(apt_origin_of dl.cloudsmith.io/public/caddy/stable <<<"$policy")" "Caddy origin"
assert_eq "" "$(apt_origin_of example.org <<<"$policy")" "unknown repository"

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
assert_contains "$ak" "restrict,command=\"sudo -n /usr/local/sbin/yomi-connect-activate\" $DEPLOY_KEY"$'\n'
assert_contains "$ak" "restrict,command=\"sudo -n /usr/local/sbin/yomi-connect-activate\" $MANUAL_KEY"
assert_eq 2 "$(grep -c '^restrict,command=' <<<"$ak")" "deploy keys"
ak=$(rendered render_deploy_authorized_keys 'DEPLOY_SSH_KEY=' "DEPLOY_PUBKEYS=\"$DEPLOY_KEY"$'\n\n'"$MANUAL_KEY\"")
assert_eq 2 "$(grep -c '^restrict,command=' <<<"$ak")" "deploy keys from DEPLOY_PUBKEYS only"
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

test_case "TV app: keys are required with TV_APP_HOST and ignored (with a warning) without it"
check_config
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "TV_DEPLOY_PUBKEYS/TV_RELEASE_SIGNING_PUBKEYS are ignored"
check_config "TV_APP_HOST=tv-app.yomi.watch"
assert_eq 0 "$RC" "exit code with TV_APP_HOST"
assert_not_contains "$OUT" "are ignored"
# The owner's release key may sign both Connect and TV releases.
check_config "TV_APP_HOST=tv-app.yomi.watch" "TV_RELEASE_SIGNING_PUBKEYS=\"$SIGN_OWNER\""
assert_eq 0 "$RC" "exit code with a shared owner signing key"

TVENV=TV_APP_HOST=tv-app.yomi.watch
test_case "TV app: deploy-tv user with a forced command per key, and sudoers"
ak=$(rendered render_tv_deploy_authorized_keys "$TVENV")
assert_contains "$ak" "restrict,command=\"sudo -n /usr/local/sbin/yomi-tv-activate\" $TV_DEPLOY"$'\n'
assert_contains "$ak" "restrict,command=\"sudo -n /usr/local/sbin/yomi-tv-activate\" $TV_MANUAL"
assert_eq 2 "$(grep -c '^restrict,command=' <<<"$ak")" "TV deploy keys"
assert_not_contains "$ak" "yomi-connect-activate"
assert_not_contains "$ak" "$(cut -d' ' -f2 <<<"$DEPLOY_KEY")" "TV authorized_keys"
assert_not_contains "$(rendered render_deploy_authorized_keys "$TVENV")" "$(cut -d' ' -f2 <<<"$TV_DEPLOY")" "Connect authorized_keys"
tv_sudoers=$(rendered render_tv_deploy_sudoers "$TVENV")
assert_eq "# Managed by yomi-connect setup-vps.sh"$'\n''deploy-tv ALL=(root) NOPASSWD: /usr/local/sbin/yomi-tv-activate ""' "$tv_sudoers" "TV sudoers"
if command -v visudo >/dev/null 2>&1; then
	printf '%s\n' "$tv_sudoers" >"$WORK/sudoers"
	visudo -cqf "$WORK/sudoers" || fail_test "visudo rejects: $tv_sudoers"
fi
assert_eq "# Managed by yomi-connect setup-vps.sh: read by yomi-tv-activate."$'\n'"TV_APP_HOST=tv-app.yomi.watch" \
	"$(rendered render_tv_app_conf "TV_APP_HOST=tv-app.yomi.watch.")" "tv-app.conf"

test_case "TV app: sshd lets deploy-tv log in only with TV_APP_HOST"
assert_contains "$(rendered render_sshd "$TVENV")" $'\nAllowUsers alice deploy deploy-tv\n'
assert_contains "$(rendered render_sshd "$TVENV" 'DEPLOY_SSH_KEY=' 'DEPLOY_PUBKEYS=')" $'\nAllowUsers alice deploy-tv\n'
assert_contains "$(rendered render_sshd)" $'\nAllowUsers alice deploy\n'

test_case "TV app: signers file in the yomi-tv-release namespace only"
signers=$(rendered render_tv_release_signers "$TVENV")
assert_contains "$signers" "release-owner namespaces=\"yomi-tv-release\" $(cut -d' ' -f1,2 <<<"$SIGN_OWNER")"$'\n'
assert_contains "$signers" "yomi-tv-release-ci namespaces=\"yomi-tv-release\" $(cut -d' ' -f1,2 <<<"$TV_SIGN_CI")"
assert_not_contains "$signers" "yomi-connect-release\""
assert_not_contains "$signers" "$(cut -d' ' -f2 <<<"$SIGN_CI")" "TV signers (Connect's CI key)"
printf '%s\n' "$signers" >"$WORK/tv-signers"
# tv_sig <key> <namespace>: signs the payload afresh.
tv_sig() { rm -f "$WORK/payload.sig" && ssh-keygen -q -Y sign -f "$WORK/$1" -n "$2" "$WORK/payload" >/dev/null 2>&1; }
verifies() { ssh-keygen -Y verify -f "$WORK/$1" -I "$2" -n "$3" -s "$WORK/payload.sig" <"$WORK/payload" >/dev/null 2>&1; }
tv_sig yomi-tv-release-ci yomi-tv-release
verifies tv-signers yomi-tv-release-ci yomi-tv-release || fail_test "a TV signature does not verify with the rendered TV signers file"
tv_sig release-owner yomi-connect-release
! verifies tv-signers release-owner yomi-connect-release || fail_test "a Connect signature verifies with the TV signers file"
tv_sig release-owner yomi-tv-release
verifies tv-signers release-owner yomi-tv-release || fail_test "the owner's TV signature does not verify with the TV signers file"
! verifies signers release-owner yomi-tv-release || fail_test "a TV signature verifies with Connect's signers file"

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
for f in yomi-connect.service.tmpl yomi-connect-backup.service.tmpl yomi-connect-backup.timer \
	yomi-connect-watchdog.service yomi-connect-watchdog.timer sshd-hardening.conf.tmpl \
	fail2ban-yomi.local powerdns.pref pdns.conf.tmpl Caddyfile.tmpl Caddyfile-tv-app.tmpl unattended-upgrades.conf.tmpl; do
	assert_file_exists "$DEPLOY_DIR/files/$f"
done
for f in activate.sh backup.sh watchdog.sh tv-activate.sh; do
	assert_file_exists "$DEPLOY_DIR/$f"
done
if command -v systemd-analyze >/dev/null 2>&1 && [[ -d /run/systemd/system ]]; then
	systemd-analyze verify "$DEPLOY_DIR"/files/*.service "$DEPLOY_DIR"/files/*.timer 2>&1 | grep -v 'not executable\|No such file' || true
	# The templated units, rendered.
	for fn in render_service render_backup_service; do
		rendered "$fn" >"$WORK/${fn#render_}.service"
		systemd-analyze verify "$WORK/${fn#render_}.service" 2>&1 | grep -v 'not executable\|No such file' || true
	done
fi

finish
