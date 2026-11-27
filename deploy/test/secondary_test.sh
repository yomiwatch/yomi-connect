#!/usr/bin/env bash
# shellcheck disable=SC2030,SC2031 # subshells only read DEPLOY_DIR
# Tests for deploy/setup-secondary.sh: secondary.env validation and the
# rendered NSD configuration. Sources the script (main does not run) and never
# touches the host.
# shellcheck source=deploy/test/lib.sh
source "$(dirname "$0")/lib.sh"
# shellcheck source=deploy/setup-secondary.sh
source "$DEPLOY_DIR/setup-secondary.sh"

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

ADMIN_KEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJr655MOQI4qusNuXmpu2jZc0s1BmTRJLaqDh0MzCDvQ test-admin"
SECRET=c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0

# Writes a valid secondary.env plus any extra lines given as arguments.
write_env() {
	cat >"$WORK/secondary.env" <<EOF
ADMIN_USER=alice
ADMIN_SSH_KEY="$ADMIN_KEY"
VPS_IPV4=198.51.100.20
VPS_IPV6=2001:db8::20
PRIMARY_IPS="203.0.113.10 2001:db8::10"
TSIG_SECRET=$SECRET
EOF
	chmod 600 "$WORK/secondary.env"
	local line
	for line in "$@"; do printf '%s\n' "$line" >>"$WORK/secondary.env"; done
}

# check_config [extra lines...]: validates in a subshell; sets OUT and RC.
check_config() {
	write_env "$@"
	RC=0
	OUT=$(
		# shellcheck disable=SC1091
		source "$WORK/secondary.env"
		validate_config 2>&1
	) || RC=$?
}

# rendered <function> [extra secondary.env lines...]: prints its output.
rendered() {
	local fn=$1
	shift
	write_env "$@"
	(
		# shellcheck disable=SC1091
		source "$WORK/secondary.env"
		validate_config >/dev/null 2>&1
		derive_values
		"$fn"
	)
}

invalid() {
	check_config "$1"
	assert_eq 1 "$RC" "exit code for $1"
	assert_contains "$OUT" "$2" "error for $1"
}

test_case "the example config has every setting the script reads"
example=$(grep -oE '^[A-Z_0-9]+=' "$DEPLOY_DIR/secondary.env.example" | tr -d '=' | sort | tr '\n' ' ')
for v in ADMIN_USER ADMIN_SSH_KEY ADMIN_SUDO VPS_IPV4 VPS_IPV6 NS_HOST ZONE PRIMARY_IPS \
	TSIG_KEY_NAME TSIG_ALGORITHM TSIG_SECRET DNS_RATELIMIT_QPS AUTO_REBOOT_TIME; do
	assert_contains "$example" "$v " "secondary.env.example variables"
done

test_case "a valid config passes, with the defaults"
check_config
assert_eq 0 "$RC" "exit code"
assert_not_contains "$OUT" "ERROR"
out=$(
	# shellcheck disable=SC1091
	source "$WORK/secondary.env"
	validate_config >/dev/null 2>&1
	derive_values
	echo "$ZONE $NS_HOST $TSIG_KEY_NAME $TSIG_ALGORITHM $AUTO_REBOOT $AUTO_REBOOT_TIME $SSH_ALLOW_USERS"
)
assert_eq "yomi.direct ns2.yomi.watch yomi-axfr hmac-sha256 true 05:30 alice" "$out" "defaults"

test_case "--check runs the script itself"
write_env
RC=0
OUT=$(bash "$DEPLOY_DIR/setup-secondary.sh" --check --config "$WORK/secondary.env" 2>&1) || RC=$?
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "configuration OK"

test_case "a missing config file names the example"
RC=0
OUT=$(bash "$DEPLOY_DIR/setup-secondary.sh" --check --config "$WORK/missing.env" 2>&1) || RC=$?
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "copy secondary.env.example to secondary.env"

test_case "invalid settings are refused"
invalid "TSIG_SECRET=" "TSIG_SECRET is required"
invalid "TSIG_SECRET=not-base64!" "TSIG_SECRET must be base64"
invalid "PRIMARY_IPS=" "PRIMARY_IPS is required"
invalid "PRIMARY_IPS=ns1.yomi.watch" "'ns1.yomi.watch' is not an IP address"
invalid "PRIMARY_IPS=203.0.113.0/24" "is not an IP address"
invalid "PRIMARY_IPS=198.51.100.20" "this server's own address"
invalid "PRIMARY_IPS=\"203.0.113.10 2001:DB8::20\"" "this server's own address"
invalid "VPS_IPV4=10.0.0.5" "VPS_IPV4 must be a public address"
invalid "VPS_IPV6=nope" "VPS_IPV6 must be an IPv6 address"
invalid "NS_HOST=ns2.yomi.direct" "NS_HOST must be outside ZONE"
invalid "ZONE=Yomi.Direct" "ZONE must be a lowercase DNS name"
invalid "ADMIN_USER=nsd" "reserved"
invalid "ADMIN_SSH_KEY=nope" "ADMIN_SSH_KEY"
invalid "TSIG_ALGORITHM=hmac-md5" "TSIG_ALGORITHM"
invalid "AUTO_REBOOT_TIME=5:30" "AUTO_REBOOT_TIME"
invalid "DNS_RATELIMIT_QPS=lots" "DNS_RATELIMIT_QPS"

test_case "warnings: no rate limit, the primary's reboot time"
check_config "DNS_RATELIMIT_QPS=0" "AUTO_REBOOT_TIME=04:30"
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "no per-source rate limit"
assert_contains "$OUT" "the primary's default"

test_case "AUTO_REBOOT_TIME empty: no automatic reboots"
out=$(
	write_env "AUTO_REBOOT_TIME="
	# shellcheck disable=SC1091
	source "$WORK/secondary.env"
	validate_config >/dev/null 2>&1
	derive_values
	echo "$AUTO_REBOOT"
)
assert_eq false "$out" "AUTO_REBOOT"

test_case "a trailing dot on ZONE and NS_HOST is dropped"
check_config "ZONE=yomi.direct." "NS_HOST=ns2.yomi.watch."
assert_eq 0 "$RC" "exit code"

test_case "NSD config: own addresses, the key, transfers and NOTIFY from the primary only"
conf=$(rendered render_nsd_conf)
assert_contains "$conf" $'server:\n\tip-address: 198.51.100.20\n\tip-address: 2001:db8::20\n'
assert_not_contains "$conf" "127.0.0.1"
assert_contains "$conf" "hide-version: yes"
assert_contains "$conf" $'key:\n\tname: "yomi-axfr"\n\talgorithm: hmac-sha256\n\tsecret: "'"$SECRET"'"'
assert_contains "$conf" $'zone:\n\tname: "yomi.direct"\n\tzonefile: "yomi.direct.zone"\n'
assert_contains "$conf" $'\toutgoing-interface: 198.51.100.20\n\toutgoing-interface: 2001:db8::20\n'
assert_eq "" "$(sed -n '/^server:/,/^$/p' <<<"$conf" | grep outgoing-interface)" "outgoing-interface under server:"
assert_contains "$conf" $'\trequest-xfr: AXFR 203.0.113.10 yomi-axfr\n\trequest-xfr: AXFR 2001:db8::10 yomi-axfr'
assert_contains "$conf" $'\tallow-notify: 203.0.113.10 NOKEY\n\tallow-notify: 203.0.113.10 yomi-axfr\n'
assert_contains "$conf" $'\tallow-notify: 2001:db8::10 NOKEY\n'
assert_not_contains "$conf" "provide-xfr"
assert_not_contains "$(grep request-xfr <<<"$conf")" "NOKEY" "request-xfr lines"

test_case "NSD config without IPv6"
conf=$(rendered render_nsd_conf "VPS_IPV6=" "PRIMARY_IPS=203.0.113.10")
assert_eq 1 "$(grep -c 'ip-address:' <<<"$conf")" "ip-address lines"
assert_eq 1 "$(grep -c 'outgoing-interface:' <<<"$conf")" "outgoing-interface lines"
assert_eq 1 "$(grep -c 'request-xfr:' <<<"$conf")" "request-xfr lines"

test_case "nsd-checkconf accepts the rendered config (when NSD is installed)"
if command -v nsd-checkconf >/dev/null 2>&1; then
	rendered render_nsd_conf >"$WORK/nsd.conf"
	RC=0
	OUT=$(nsd-checkconf "$WORK/nsd.conf" 2>&1) || RC=$?
	assert_eq 0 "$RC" "nsd-checkconf: $OUT"
else
	echo "  (nsd-checkconf not installed; smoke_secondary.sh checks it)"
fi

test_case "firewall: only DNS besides SSH"
assert_eq "53 DNS (NSD, secondary)" "$(firewall_rules)" "firewall_rules"

test_case "the DNS rate limit exempts the primary's addresses only"
ratelimit4() { render_dns_ratelimit 4; }
ratelimit6() { render_dns_ratelimit 6; }
v4=$(rendered ratelimit4)
v6=$(rendered ratelimit6)
assert_contains "$v4" "-A yomi-dns-limit -s 203.0.113.10 -j RETURN"
assert_not_contains "$v4" "2001:db8::10"
assert_contains "$v6" "-A yomi-dns-limit -s 2001:db8::10 -j RETURN"
assert_eq 1 "$(grep -c -- '-j RETURN' <<<"$v4")" "IPv4 exemptions"

test_case "messages name setup-secondary.sh"
assert_eq setup-secondary.sh "$SETUP_SCRIPT" "SETUP_SCRIPT"

test_case "the summary: registrar record, the primary's settings, how to re-run"
out=$(
	write_env
	# shellcheck disable=SC1091
	source "$WORK/secondary.env"
	validate_config >/dev/null 2>&1
	derive_values
	SSH_HARDENED=1
	print_summary
)
assert_contains "$out" "ns2.yomi.watch."
assert_contains "$out" "198.51.100.20"
assert_contains "$out" "SECONDARY_AXFR_IPS  add 198.51.100.20 2001:db8::20"
assert_contains "$out" "SECONDARY_NS        add ns2.yomi.watch"
assert_contains "$out" "dig +norecurse @203.0.113.10 yomi.direct SOA"
assert_contains "$out" "deploy/remote-setup.sh --secondary"
assert_not_contains "$out" "$SECRET" "summary (TSIG secret)"

finish
