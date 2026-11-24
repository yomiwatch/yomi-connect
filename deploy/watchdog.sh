#!/usr/bin/env bash
# Health watchdog for yomi-connect and PowerDNS.
#
# Installed by setup-vps.sh as /usr/local/sbin/yomi-connect-watchdog and run
# every minute by yomi-connect-watchdog.timer. Each run checks:
#   - yomi-connect: curl http://127.0.0.1:8080/healthz
#   - pdns:         dig @127.0.0.1 <zone> SOA returns an answer
# A service that fails 3 consecutive checks is restarted. Failure counters
# live in the runtime directory (/run/yomi-connect-watchdog), so a reboot
# resets them. Services that are stopped on purpose (inactive) are skipped,
# and so is yomi-connect while a deploy is running. Output goes to the journal.
set -euo pipefail

ZONE="${YOMI_ZONE:-s.yomi.watch}"
STATE_DIR="${RUNTIME_DIRECTORY:-/run/yomi-connect-watchdog}"
ACTIVATE_LOCK="${YOMI_ACTIVATE_LOCK:-/run/lock/yomi-connect-activate.lock}"
HEALTH_URL="http://127.0.0.1:8080/healthz"
THRESHOLD=3

check_yomi_connect() {
	curl -fsS --max-time 5 -o /dev/null "$HEALTH_URL" 2>/dev/null
}

check_pdns() {
	local answer
	answer=$(dig +short +time=3 +tries=1 @127.0.0.1 "$ZONE" SOA 2>/dev/null) || return 1
	[[ -n $answer ]]
}

deploy_running() {
	[[ -e $ACTIVATE_LOCK ]] || return 1
	! flock -n "$ACTIVATE_LOCK" true 2>/dev/null
}

# watch <name> <unit> <check function>
watch() {
	local name=$1 unit=$2 check=$3 state count=0
	state="$STATE_DIR/$name.failures"
	[[ -f $state ]] && count=$(<"$state")
	[[ $count =~ ^[0-9]+$ ]] || count=0

	case "$(systemctl is-active "$unit" 2>/dev/null || true)" in
	active | activating | reloading | failed) ;;
	*)
		# Stopped on purpose (or not installed yet): nothing to watch.
		rm -f "$state"
		return 0
		;;
	esac
	if [[ $name == yomi-connect ]] && deploy_running; then
		return 0
	fi

	if "$check"; then
		if ((count > 0)); then
			echo "$name: healthy again after $count failed check(s)"
		fi
		rm -f "$state"
		return 0
	fi

	count=$((count + 1))
	if ((count < THRESHOLD)); then
		echo "$name: health check failed ($count/$THRESHOLD)"
		echo "$count" >"$state"
		return 0
	fi
	echo "$name: health check failed $count times in a row; restarting $unit"
	rm -f "$state"
	if ! systemctl restart "$unit"; then
		echo "$name: restarting $unit failed" >&2
		return 1
	fi
}

main() {
	mkdir -p "$STATE_DIR"
	local rc=0
	watch yomi-connect yomi-connect.service check_yomi_connect || rc=1
	watch pdns pdns.service check_pdns || rc=1
	return "$rc"
}

main "$@"
