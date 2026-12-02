#!/usr/bin/env bash
# Optional smoke test: runs setup-vps.sh in Debian 12 and 13 containers
# (systemd, ufw and sshd reload skipped via YOMI_SETUP_NO_SYSTEMD=1), then
# starts pdns_server by hand and checks DNS, the API, TSIG AXFR, the backup
# script and that a second run changes nothing. Needs Docker and internet.
#
#     deploy/test/smoke_container.sh          # Debian 12 and 13
#     DEBIAN_VERSIONS=13 deploy/test/smoke_container.sh
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)

if [[ ${1:-} != --inside ]]; then
	rc=0
	for v in ${DEBIAN_VERSIONS:-12 13}; do
		echo "===== debian:$v"
		docker run --rm --cap-add NET_ADMIN -v "$repo:/src:ro" "debian:$v" \
			bash /src/deploy/test/smoke_container.sh --inside || rc=1
	done
	exit "$rc"
fi

# ---- inside the container -------------------------------------------------
export DEBIAN_FRONTEND=noninteractive
IP=203.0.113.10
ZONE=yomi.direct
failures=0
check() {
	local what=$1
	shift
	if "$@"; then
		echo "ok   $what"
	else
		echo "FAIL $what"
		failures=$((failures + 1))
	fi
}

apt-get update -qq >/dev/null
apt-get install -y -qq iproute2 openssh-server procps age >/dev/null
ip addr add "$IP/32" dev lo
mkdir -p /run/sshd
ssh-keygen -q -t ed25519 -N '' -C release-ci -f /root/release-ci
ssh-keygen -q -t ed25519 -N '' -C yomi-tv-release-ci -f /root/tv-release-ci
ssh-keygen -q -t ed25519 -N '' -C yomi-tv-deploy -f /root/tv-deploy
age-keygen -o /root/backup.agekey 2>/dev/null

cat >/root/vps.env <<EOF
RELEASE_SIGNING_PUBKEYS="$(cat /root/release-ci.pub)"
TV_DEPLOY_PUBKEYS="$(cat /root/tv-deploy.pub)"
TV_RELEASE_SIGNING_PUBKEYS="$(cat /root/release-ci.pub)
$(cat /root/tv-release-ci.pub)"
BACKUP_AGE_RECIPIENTS=$(age-keygen -y /root/backup.agekey)
EOF
cat >>/root/vps.env <<'EOF'
ADMIN_USER=alice
ADMIN_SSH_KEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJr655MOQI4qusNuXmpu2jZc0s1BmTRJLaqDh0MzCDvQ test-admin"
DEPLOY_SSH_KEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDGu5v+kCwogc0AHobHqyNYOB0D0DBT5tZvRzID0TG6C test-deploy"
VPS_IPV4=203.0.113.10
# Names that do not exist, so no NOTIFY leaves the container. 127.0.0.1 is
# listed as the secondary's address: with TSIG configured it still must not
# be able to transfer the zone without the key.
SECONDARY_NS="ns2.example.invalid ns3.example.invalid"
SECONDARY_AXFR_IPS="127.0.0.1"
SECONDARY_NOTIFY_IPS="127.0.0.1"
PSL_TXT=https://github.com/publicsuffix/list/pull/1234
TV_APP_HOST=tv-app.yomi.watch
EOF

echo "---- first run"
YOMI_SETUP_NO_SYSTEMD=1 bash /src/deploy/setup-vps.sh --config /root/vps.env --yes >/root/run1.log 2>&1 || {
	cat /root/run1.log
	echo "FAIL first run"
	exit 1
}
tail -n 60 /root/run1.log

pdns_server --daemon=no --guardian=no --disable-syslog --write-pid=no --setuid=pdns --setgid=pdns >/root/pdns.log 2>&1 &
for _ in $(seq 1 20); do
	dig +short +time=1 +tries=1 @127.0.0.1 "$ZONE" SOA | grep -q . && break
	sleep 0.5
done

api_key=$(sed -n 's/^POWERDNS_API_KEY=//p' /etc/yomi-connect/env)
tsig=$(sed -n 's/^TSIG_SECRET=//p' /etc/yomi-connect/secrets)
serial() { dig +short @127.0.0.1 "$ZONE" SOA | awk '{print $3}'; }

check "SOA on 127.0.0.1" bash -c "dig +norecurse @127.0.0.1 $ZONE SOA | grep -q 'flags: qr aa'"
check "SOA on the public address" bash -c "dig +short @$IP $ZONE SOA | grep -q '^ns1.yomi.watch. hostmaster.yomi.watch. '"
check "NS records" bash -c "[[ \$(dig +short @127.0.0.1 $ZONE NS | sort | tr '\n' ' ') == 'ns1.yomi.watch. ns2.example.invalid. ns3.example.invalid. ' ]]"
check "_psl TXT" bash -c "dig +short @127.0.0.1 _psl.$ZONE TXT | grep -q publicsuffix"
check "version.bind hidden" bash -c "! dig +short @127.0.0.1 version.bind TXT CH | grep -qi '[0-9]\.[0-9]'"
before=$(serial)
check "API: set an A record like yomi-connect does" curl -fsS -o /dev/null -X PATCH \
	-H "X-API-Key: $api_key" -H 'Content-Type: application/json' \
	--data "{\"rrsets\":[{\"name\":\"abc123.$ZONE.\",\"type\":\"A\",\"ttl\":60,\"changetype\":\"REPLACE\",\"records\":[{\"content\":\"192.168.1.20\",\"disabled\":false}]}]}" \
	"http://127.0.0.1:8081/api/v1/servers/localhost/zones/$ZONE."
check "A record served" bash -c "[[ \$(dig +short @127.0.0.1 abc123.$ZONE A) == 192.168.1.20 ]]"
after=$(serial)
check "API change increased the SOA serial ($before -> $after)" test "$after" -gt "$before"
check "API rejects a wrong key" bash -c "! curl -fsS -o /dev/null -H 'X-API-Key: wrong' http://127.0.0.1:8081/api/v1/servers/localhost/zones"
check "API rrset filtering (needs 4.8+)" bash -c "curl -fsS -H 'X-API-Key: $api_key' 'http://127.0.0.1:8081/api/v1/servers/localhost/zones/$ZONE.?rrset_name=abc123.$ZONE.&rrset_type=A' | grep -q 192.168.1.20"
check "allow-axfr-ips is empty while TSIG is configured" grep -qx 'allow-axfr-ips=' /etc/powerdns/pdns.d/yomi.conf
check "AXFR without TSIG refused (127.0.0.1 is listed as secondary)" bash -c "! dig +noall +answer @127.0.0.1 $ZONE AXFR | grep -q SOA"
check "AXFR with the TSIG key works" bash -c "dig +noall +answer @127.0.0.1 $ZONE AXFR -y hmac-sha256:yomi-axfr:$tsig | grep -q SOA"
check "sshd: root login off" bash -c "sshd -T | grep -qx 'permitrootlogin no'"
check "sshd: passwords off" bash -c "sshd -T | grep -qx 'passwordauthentication no'"
check "deploy key is restricted" grep -q '^restrict,command="sudo -n /usr/local/sbin/yomi-connect-activate" ssh-ed25519' /home/deploy/.ssh/authorized_keys
check "deploy sudo: only the activate command" bash -c "sudo -l -U deploy | grep -q 'NOPASSWD: /usr/local/sbin/yomi-connect-activate \"\"'"
check "admin has sudo" bash -c "sudo -l -U alice | grep -q '(ALL : ALL) NOPASSWD: ALL'"
check "env file is root-only" bash -c "[[ \$(stat -c '%a %U' /etc/yomi-connect/env) == '600 root' ]]"
check "PowerDNS config has only hashes of the API key and web password" bash -c "! grep -qF '$api_key' /etc/powerdns/pdns.d/yomi.conf && grep -q '^api-key=\\\$scrypt\\\$' /etc/powerdns/pdns.d/yomi.conf && grep -q '^webserver-password=\\\$scrypt\\\$' /etc/powerdns/pdns.d/yomi.conf"
check "the secrets file has no plaintext API key" bash -c "! grep -qF '$api_key' /etc/yomi-connect/secrets"
check "web pages need the webserver password" bash -c "[[ \$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8081/) == 401 ]]"
check "release signers file" bash -c "[[ \$(stat -c '%a %U' /etc/yomi-connect/release-signers) == '644 root' ]] && grep -q '^release-ci namespaces=\"yomi-connect-release\" ssh-ed25519 ' /etc/yomi-connect/release-signers"
check "DNS rate limit in ufw's before.rules and before6.rules" bash -c "grep -q 'hashlimit-name yomi-dns-udp' /etc/ufw/before.rules && grep -q 'hashlimit-name yomi-dns6-udp' /etc/ufw/before6.rules"
check "secondary exempt from the DNS rate limit" grep -q -- '-A yomi-dns-limit -s 127.0.0.1 -j RETURN' /etc/ufw/before.rules
check "Caddy runtime directory drop-in" grep -qx 'RuntimeDirectory=caddy' /etc/systemd/system/caddy.service.d/10-yomi-admin-socket.conf
check "Caddyfile is valid with the admin socket" caddy validate --adapter caddyfile --config /etc/caddy/Caddyfile
check "Caddyfile has the TV app site" grep -qx 'tv-app.yomi.watch {' /etc/caddy/Caddyfile
check "TV app releases directory" bash -c "[[ \$(stat -c '%a %U' /var/www/yomi-tv/releases) == '755 root' && ! -e /var/www/yomi-tv/current ]]"
check "sshd AllowUsers" bash -c "sshd -T | grep -qx 'allowusers alice' && sshd -T | grep -qx 'allowusers deploy' && sshd -T | grep -qx 'allowusers deploy-tv'"
check "TV deploy key is restricted" grep -q '^restrict,command="sudo -n /usr/local/sbin/yomi-tv-activate" ssh-ed25519' /home/deploy-tv/.ssh/authorized_keys
check "TV deploy keys are root-owned" bash -c "[[ \$(stat -c '%a %U' /home/deploy-tv/.ssh/authorized_keys) == '644 root' && \$(stat -c '%U' /home/deploy-tv/.ssh) == root ]]"
check "TV deploy sudo: only yomi-tv-activate" bash -c "sudo -l -U deploy-tv | grep -q 'NOPASSWD: /usr/local/sbin/yomi-tv-activate \"\"' && ! sudo -l -U deploy-tv | grep -q yomi-connect-activate"
check "Connect deploy user cannot run yomi-tv-activate" bash -c "! sudo -l -U deploy | grep -q yomi-tv-activate"
check "yomi-tv-activate installed root-owned" bash -c "[[ \$(stat -c '%a %U' /usr/local/sbin/yomi-tv-activate) == '755 root' ]] && cmp -s /usr/local/sbin/yomi-tv-activate /src/deploy/tv-activate.sh"
check "TV release signers file" bash -c "[[ \$(stat -c '%a %U' /etc/yomi-connect/tv-release-signers) == '644 root' ]] && grep -q '^yomi-tv-release-ci namespaces=\"yomi-tv-release\" ssh-ed25519 ' /etc/yomi-connect/tv-release-signers && ! grep -q yomi-connect-release /etc/yomi-connect/tv-release-signers"
check "TV app config" grep -qx 'TV_APP_HOST=tv-app.yomi.watch' /etc/yomi-connect/tv-app.conf

echo "---- TV app releases through a real Caddy (local CA instead of ACME)"
# The generated Caddyfile plus "local_certs": Caddy's own CA, so no ACME
# from inside the container. yomi-tv-activate checks with curl -k.
mkdir -p /run/caddy
sed '0,/^{$/s//{\n\tlocal_certs\n\tskip_install_trust/' /etc/caddy/Caddyfile >/root/Caddyfile.local
# Starts Caddy and waits until it answers TLS for the TV app (the local CA
# issues the certificate in the background).
caddy_start() {
	caddy start --config /root/Caddyfile.local --adapter caddyfile >>/root/caddy.log 2>&1 || return 1
	for _ in $(seq 1 30); do
		curl -sk -o /dev/null --max-time 2 --resolve tv-app.yomi.watch:443:127.0.0.1 https://tv-app.yomi.watch/ && return 0
		sleep 0.5
	done
	return 1
}
caddy_stop() { caddy stop --config /root/Caddyfile.local --adapter caddyfile >>/root/caddy.log 2>&1; }
check "Caddy starts with the generated Caddyfile" caddy_start
# shellcheck source=deploy/test/tv_pack.sh
source /src/deploy/test/tv_pack.sh
# tv_release <version> <marker> [key] [namespace]: packs, signs and streams a
# release as the deploy-tv user, through sudo, like the forced command.
tv_release() {
	local v=$1 key=${3:-/root/tv-release-ci} ns=${4:-yomi-tv-release} w
	w=$(mktemp -d)
	mkdir -p "$w/dist/assets"
	printf '<!doctype html><title>%s</title>\n' "$2" >"$w/dist/index.html"
	printf 'console.log("%s")\n' "$2" >"$w/dist/assets/index-$2.js"
	mkdir "$w/pack" && pack_dist "$w/dist" "$w/r.tar.gz" "$w/pack"
	ssh-keygen -q -Y sign -f "$key" -n "$ns" "$w/r.tar.gz" >/dev/null 2>&1
	{ printf '%s %s %s\n' "$v" "$(sha256sum "$w/r.tar.gz" | cut -d' ' -f1)" "$(base64 -w0 <"$w/r.tar.gz.sig")"; cat "$w/r.tar.gz"; } |
		runuser -u deploy-tv -- sudo -n /usr/local/sbin/yomi-tv-activate >>/root/tv.log 2>&1
	local rc=$?
	rm -rf "$w"
	return "$rc"
}
served() { curl -fsS -k --max-time 5 --resolve tv-app.yomi.watch:443:127.0.0.1 "https://tv-app.yomi.watch$1"; }
tv_current() { readlink /var/www/yomi-tv/current; }
# A release as the first admin path (deploy-tv.sh with sudo) left it.
mkdir -p /var/www/yomi-tv/releases/20261126T190400Z-5217a6f
printf '<!doctype html><title>legacy</title>\n' >/var/www/yomi-tv/releases/20261126T190400Z-5217a6f/index.html
ln -sfn releases/20261126T190400Z-5217a6f /var/www/yomi-tv/current
check "the old release is served" bash -c "$(declare -f served); served / | grep -q legacy"
check "deploy-tv installs a signed release" tv_release v0.1.0 first
check "Caddy serves it" bash -c "$(declare -f served); served / | grep -q '<title>first</title>' && served /assets/index-first.js | grep -q first"
check "index.html is revalidated, assets are immutable" bash -c "$(declare -f served); curl -sSk -o /dev/null -D - --resolve tv-app.yomi.watch:443:127.0.0.1 https://tv-app.yomi.watch/ | grep -qi '^cache-control: no-cache' && curl -sSk -o /dev/null -D - --resolve tv-app.yomi.watch:443:127.0.0.1 https://tv-app.yomi.watch/assets/index-first.js | grep -qi 'immutable'"
check "release files are root:root 0644" bash -c "[[ \$(stat -c '%a %U:%G' /var/www/yomi-tv/releases/v0.1.0/index.html) == '644 root:root' ]]"
check "a Connect-namespace signature is refused" bash -c "$(declare -f tv_release pack_dist die); ! tv_release v0.2.0 connectns /root/release-ci yomi-connect-release"
check "the Connect signing key works in the TV namespace (listed for both)" tv_release v0.2.0 second
check "deploy-tv cannot list or switch (sudo allows no arguments)" bash -c "! runuser -u deploy-tv -- sudo -n /usr/local/sbin/yomi-tv-activate --list >/dev/null 2>&1"
caddy_stop
check "with Caddy down a deploy fails and current stays" bash -c "$(declare -f tv_release pack_dist die); ! tv_release v0.3.0 third && [[ \$(readlink /var/www/yomi-tv/current) == releases/v0.2.0 && ! -e /var/www/yomi-tv/releases/v0.3.0 ]]"
caddy_start
check "--list shows the old release and the new ones" bash -c "out=\$(/usr/local/sbin/yomi-tv-activate --list) && grep -q '^\* v0.2.0' <<<\"\$out\" && grep -q '20261126T190400Z-5217a6f' <<<\"\$out\""
check "--switch back to the old release" bash -c "/usr/local/sbin/yomi-tv-activate --switch 20261126T190400Z-5217a6f >>/root/tv.log 2>&1 && $(declare -f served); served / | grep -q legacy"
caddy_stop
check "journald retention" grep -qx 'MaxRetentionSec=30day' /etc/systemd/journald.conf.d/50-yomi-retention.conf
check "no origin warnings for unattended-upgrades" bash -c "! grep -q 'unattended-upgrades will NOT update' /root/run1.log"
check "fail2ban jail parses" bash -c "fail2ban-client -d 2>/dev/null | grep -q \"'sshd'\""
check "pdns-server >= 4.9" dpkg --compare-versions "$(dpkg-query -W -f '${Version}' pdns-server)" ge 4.9
check "apt pins pdns to repo.powerdns.com" bash -c "apt-cache policy pdns-server | grep -A1 '^ \*\*\*' | grep -q repo.powerdns.com"
check "unattended-upgrades sees the PowerDNS and Caddy origins" bash -c "unattended-upgrade --dry-run -d 2>&1 | grep -i 'allowed origins' | grep -q 'origin=PowerDNS' "

BACKUP_DIR=/var/backups/yomi-connect /usr/local/sbin/yomi-connect-backup >/root/backup.log 2>&1 || cat /root/backup.log
check "encrypted backup of the PowerDNS database" bash -c "age -d -i /root/backup.agekey /var/backups/yomi-connect/\$(date +%F)/pdns.sqlite3.gz.age | gunzip -c > /tmp/b.db && sqlite3 /tmp/b.db 'select count(*) from records' | grep -q '[1-9]'"
check "no plaintext backups" bash -c "! find /var/backups/yomi-connect -name '*.gz' -o -name '*.sqlite3' | grep -q ."
check "backups are root-only" bash -c "[[ \$(stat -c '%a %U' /var/backups/yomi-connect/\$(date +%F)/pdns.sqlite3.gz.age) == '600 root' ]]"
check "no root-owned files next to the PowerDNS database" bash -c "! find /var/lib/powerdns -user root | grep -q ."

echo "---- second run (idempotency)"
YOMI_SETUP_NO_SYSTEMD=1 bash /src/deploy/setup-vps.sh --config /root/vps.env --yes >/root/run2.log 2>&1 || {
	cat /root/run2.log
	echo "FAIL second run"
	exit 1
}
check "second run rewrites no files" bash -c "! grep 'wrote ' /root/run2.log"
check "second run keeps the API key and TSIG secret" bash -c "grep -q '$api_key' /etc/yomi-connect/env && grep -q '$tsig' /etc/yomi-connect/secrets"
check "second run does not print the TSIG secret" bash -c "! grep -qF '$tsig' /root/run2.log"
check "zone unchanged by the second run" bash -c "[[ \$(dig +short @127.0.0.1 $ZONE NS | wc -l) == 3 ]]"

echo "---- opt-in: unsigned AXFR for 127.0.0.1"
echo 'AXFR_ALLOW_UNSIGNED_IPS="127.0.0.1"' >>/root/vps.env
YOMI_SETUP_NO_SYSTEMD=1 bash /src/deploy/setup-vps.sh --config /root/vps.env --yes >/root/run3.log 2>&1 || {
	cat /root/run3.log
	echo "FAIL opt-in run"
	exit 1
}
pkill -x pdns_server || true
sleep 1
pdns_server --daemon=no --guardian=no --disable-syslog --write-pid=no --setuid=pdns --setgid=pdns >>/root/pdns.log 2>&1 &
for _ in $(seq 1 20); do
	dig +short +time=1 +tries=1 @127.0.0.1 "$ZONE" SOA | grep -q . && break
	sleep 0.5
done
check "opt-in run warns about unsigned transfers" grep -q 'without TSIG' /root/run3.log
check "unsigned AXFR works for the opted-in address" bash -c "dig +noall +answer @127.0.0.1 $ZONE AXFR | grep -q SOA"

if ((failures)); then
	echo "---- pdns log"
	tail -n 30 /root/pdns.log
	echo "$failures check(s) FAILED"
	exit 1
fi
echo "all smoke checks passed"
