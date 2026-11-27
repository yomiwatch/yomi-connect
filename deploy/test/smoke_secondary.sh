#!/usr/bin/env bash
# Optional smoke test for setup-secondary.sh: in one Debian 12 or 13 container
# (systemd, ufw and sshd reload skipped via YOMI_SETUP_NO_SYSTEMD=1),
# setup-vps.sh sets up the primary on 203.0.113.10 and setup-secondary.sh the
# secondary on 198.51.100.20; PowerDNS and NSD are started by hand. Checks the
# TSIG transfer, that a change reaches the secondary through NOTIFY, that the
# secondary serves no transfers and that a second run changes nothing. Needs
# Docker and internet.
#
#     deploy/test/smoke_secondary.sh          # Debian 12 and 13
#     DEBIAN_VERSIONS=13 deploy/test/smoke_secondary.sh
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)

if [[ ${1:-} != --inside ]]; then
	rc=0
	for v in ${DEBIAN_VERSIONS:-12 13}; do
		echo "===== debian:$v"
		docker run --rm --cap-add NET_ADMIN -v "$repo:/src:ro" "debian:$v" \
			bash /src/deploy/test/smoke_secondary.sh --inside || rc=1
	done
	exit "$rc"
fi

# ---- inside the container -------------------------------------------------
export DEBIAN_FRONTEND=noninteractive
PRIMARY=203.0.113.10
SECONDARY=198.51.100.20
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
# run <log> <script> <config>: one setup run; stops the test when it fails.
run() {
	YOMI_SETUP_NO_SYSTEMD=1 bash "/src/deploy/$2" --config "$3" --yes >"$1" 2>&1 || {
		cat "$1"
		echo "FAIL $2 ($1)"
		exit 1
	}
}
# wait_for <address> <name> <type> <expected>: up to 20 s.
wait_for() {
	local i
	for ((i = 0; i < 40; i++)); do
		[[ $(dig +short +norecurse +time=1 +tries=1 @"$1" "$2" "$3") == "$4" ]] && return 0
		sleep 0.5
	done
	return 1
}
# NSD renames its processes ("nsd: main"), so stop it through its pid file.
stop_nsd() {
	[[ -f /run/nsd/nsd.pid ]] && kill "$(cat /run/nsd/nsd.pid)" 2>/dev/null || true
	for _ in $(seq 1 20); do pgrep -f 'nsd -c /etc/nsd/nsd.conf' >/dev/null || return 0; sleep 0.25; done
}
serial() { dig +short +norecurse @"$1" "$ZONE" SOA | awk '{print $3}'; }

apt-get update -qq >/dev/null
apt-get install -y -qq iproute2 openssh-server procps >/dev/null
ip addr add "$PRIMARY/32" dev lo
ip addr add "$SECONDARY/32" dev lo
mkdir -p /run/sshd
ssh-keygen -q -t ed25519 -N '' -C release-ci -f /root/release-ci
ADMIN_KEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJr655MOQI4qusNuXmpu2jZc0s1BmTRJLaqDh0MzCDvQ test-admin"

echo "---- primary"
cat >/root/vps.env <<EOF
ADMIN_USER=alice
ADMIN_SSH_KEY="$ADMIN_KEY"
RELEASE_SIGNING_PUBKEYS="$(cat /root/release-ci.pub)"
VPS_IPV4=$PRIMARY
# A name that does not exist, so the only NOTIFY goes to the address below.
SECONDARY_NS=ns2.example.invalid
SECONDARY_AXFR_IPS=$SECONDARY
EOF
chmod 600 /root/vps.env
run /root/primary.log setup-vps.sh /root/vps.env
# Both addresses are on lo here, so PowerDNS is told which source to use
# (on a VPS the route picks the public address the secondary knows).
pdns_server --daemon=no --guardian=no --disable-syslog --write-pid=no --setuid=pdns --setgid=pdns \
	--query-local-address="$PRIMARY" >/root/pdns.log 2>&1 &
for _ in $(seq 1 20); do [[ -n $(serial "$PRIMARY") ]] && break; sleep 0.5; done
check "the primary answers" test -n "$(serial "$PRIMARY")"
tsig=$(sed -n 's/^TSIG_SECRET=//p' /etc/yomi-connect/secrets)
api_key=$(sed -n 's/^POWERDNS_API_KEY=//p' /etc/yomi-connect/env)

echo "---- secondary"
cat >/root/secondary.env <<EOF
ADMIN_USER=alice
ADMIN_SSH_KEY="$ADMIN_KEY"
VPS_IPV4=$SECONDARY
PRIMARY_IPS=$PRIMARY
TSIG_SECRET=$tsig
EOF
chmod 600 /root/secondary.env
run /root/secondary1.log setup-secondary.sh /root/secondary.env
tail -n 25 /root/secondary1.log
mkdir -p /run/nsd
nsd -c /etc/nsd/nsd.conf -P /run/nsd/nsd.pid
for _ in $(seq 1 40); do [[ -n $(serial "$SECONDARY") ]] && break; sleep 0.5; done

check "nsd-checkconf accepts the config" nsd-checkconf /etc/nsd/nsd.conf
check "the NSD config is root:nsd 640 (TSIG secret)" bash -c "[[ \$(stat -c '%a %U:%G' /etc/nsd/nsd.conf.d/yomi.conf) == '640 root:nsd' ]]"
check "the secondary transferred the zone (TSIG)" bash -c "dig +norecurse @$SECONDARY $ZONE SOA | grep -q 'flags: qr aa'"
check "same serial on both ($(serial "$PRIMARY") / $(serial "$SECONDARY"))" test "$(serial "$PRIMARY")" == "$(serial "$SECONDARY")"
check "same NS records on both" test "$(dig +short @"$PRIMARY" "$ZONE" NS | sort)" == "$(dig +short @"$SECONDARY" "$ZONE" NS | sort)"
# PowerDNS binds its own addresses, so a wildcard socket on 53 would be NSD's.
check "NSD listens on the secondary's address, not on all addresses" bash -c "ss -Hlun 'sport = :53' | grep -q ' $SECONDARY:53 ' && ! ss -Hlun 'sport = :53' | grep -Eq ' (0\.0\.0\.0|\[::\]|\*):53 '"
check "version hidden" bash -c "! dig +short @$SECONDARY version.bind TXT CH | grep -qi '[0-9]\.[0-9]'"
check "the secondary serves no transfers, not even with the key" bash -c "! dig +noall +answer @$SECONDARY $ZONE AXFR -y hmac-sha256:yomi-axfr:$tsig | grep -q SOA"

before=$(serial "$SECONDARY")
curl -fsS -o /dev/null -X PATCH -H "X-API-Key: $api_key" -H 'Content-Type: application/json' \
	--data "{\"rrsets\":[{\"name\":\"abc123.$ZONE.\",\"type\":\"A\",\"ttl\":60,\"changetype\":\"REPLACE\",\"records\":[{\"content\":\"192.168.1.20\",\"disabled\":false}]}]}" \
	"http://127.0.0.1:8081/api/v1/servers/localhost/zones/$ZONE."
# yomi-connect asks PowerDNS for a NOTIFY after every change, like this.
curl -fsS -o /dev/null -X PUT -H "X-API-Key: $api_key" "http://127.0.0.1:8081/api/v1/servers/localhost/zones/$ZONE./notify"
check "a change reaches the secondary through NOTIFY" wait_for "$SECONDARY" "abc123.$ZONE" A 192.168.1.20
check "the serial went up ($before -> $(serial "$SECONDARY"))" test "$(serial "$SECONDARY")" -gt "$before"

check "the DNS rate limit exempts the primary" grep -q -- "-A yomi-dns-limit -s $PRIMARY -j RETURN" /etc/ufw/before.rules
check "sshd: only the admin, no root, no passwords" bash -c "sshd -T | grep -qx 'allowusers alice' && sshd -T | grep -qx 'permitrootlogin no' && sshd -T | grep -qx 'passwordauthentication no'"
check "automatic reboots at 05:30" grep -q 'Automatic-Reboot-Time "05:30"' /etc/apt/apt.conf.d/52yomi-unattended-upgrades
check "fail2ban jail parses" bash -c "fail2ban-client -d 2>/dev/null | grep -q \"'sshd'\""
check "the summary names the primary's settings" grep -q "SECONDARY_AXFR_IPS  add $SECONDARY" /root/secondary1.log
check "the summary does not print the TSIG secret" bash -c "! grep -qF '$tsig' /root/secondary1.log"

echo "---- second run (idempotency)"
run /root/secondary2.log setup-secondary.sh /root/secondary.env
check "second run rewrites no files" bash -c "! grep 'wrote ' /root/secondary2.log"

echo "---- a wrong TSIG secret is refused by the primary"
stop_nsd
sleep 1
rm -f /var/lib/nsd/*
sed -i 's/^TSIG_SECRET=.*/TSIG_SECRET=d3JvbmdzZWNyZXR3cm9uZ3NlY3JldA==/' /root/secondary.env
run /root/secondary3.log setup-secondary.sh /root/secondary.env
nsd -c /etc/nsd/nsd.conf -P /run/nsd/nsd.pid
sleep 5
check "no zone with the wrong key" bash -c "! dig +norecurse @$SECONDARY $ZONE SOA | grep -q 'flags: qr aa'"
stop_nsd

if ((failures)); then
	echo "---- pdns log"
	tail -n 30 /root/pdns.log
	echo "$failures check(s) FAILED"
	exit 1
fi
echo "all secondary smoke checks passed"
