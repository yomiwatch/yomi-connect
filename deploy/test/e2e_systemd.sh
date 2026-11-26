#!/usr/bin/env bash
# Optional end-to-end test with real systemd in a privileged Debian container:
# runs setup-vps.sh (ufw, sshd and all units for real, inside the container),
# deploys two builds of yomi-connect over SSH as the deploy user, checks
# /healthz, rollback by --switch, the backup and watchdog units and that the
# admin can log in while root cannot. Needs Docker (privileged containers),
# internet and Go.
#
#     deploy/test/e2e_systemd.sh               # Debian 12
#     DEBIAN_VERSION=13 deploy/test/e2e_systemd.sh
#
# E2E_SRC (default: this repository) and E2E_PACKAGE (default
# ./cmd/yomi-connect) select what to build; it must support -version and
# GET /healthz.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
v=${DEBIAN_VERSION:-12}
src=${E2E_SRC:-$repo}
pkg=${E2E_PACKAGE:-./cmd/yomi-connect}
name="yomi-connect-e2e-$v"
work=$(mktemp -d)
trap 'docker rm -f "$name" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT

case "$(docker info --format '{{.Architecture}}')" in
aarch64 | arm64) arch=arm64 ;;
*) arch=amd64 ;;
esac
for ver in v1.0.0 v1.1.0; do
	(cd "$src" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath \
		-ldflags "-X main.version=$ver" -o "$work/yomi-connect-$ver" "$pkg")
done
ssh-keygen -q -t ed25519 -N '' -C e2e-admin -f "$work/admin"
ssh-keygen -q -t ed25519 -N '' -C e2e-deploy -f "$work/deploy"
ssh-keygen -q -t ed25519 -N '' -C e2e-manual -f "$work/manual"
ssh-keygen -q -t ed25519 -N '' -C release-e2e -f "$work/release"
ssh-keygen -q -t ed25519 -N '' -C stranger -f "$work/stranger"
for ver in v1.0.0 v1.1.0; do
	ssh-keygen -q -Y sign -f "$work/release" -n yomi-connect-release "$work/yomi-connect-$ver"
done
cp "$work/yomi-connect-v1.1.0" "$work/unknown-signer"
ssh-keygen -q -Y sign -f "$work/stranger" -n yomi-connect-release "$work/unknown-signer"

cat >"$work/Dockerfile" <<EOF
FROM debian:$v
RUN apt-get update -qq && apt-get install -y -qq systemd systemd-sysv iproute2 openssh-server openssh-client >/dev/null && rm -f /usr/sbin/policy-rc.d
CMD ["/sbin/init"]
EOF
docker build -q -t "$name" "$work" >/dev/null
docker run -d --name "$name" --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
	-v "$repo:/src:ro" -v "$work:/work:ro" "$name" >/dev/null
sleep 5

# Written to a file: commands in it (ssh) must not read the script from stdin.
cat >"$work/inside.sh" <<'INSIDE'
set -uo pipefail
failures=0
check() {
	local what=$1
	shift
	if "$@"; then echo "ok   $what"; else echo "FAIL $what"; failures=$((failures + 1)); fi
}
ip addr add 203.0.113.10/32 dev lo
cat >/root/vps.env <<EOF
ADMIN_USER=alice
ADMIN_SSH_KEY="$(cat /work/admin.pub)"
DEPLOY_PUBKEYS="$(cat /work/deploy.pub)
$(cat /work/manual.pub)"
RELEASE_SIGNING_PUBKEYS="$(cat /work/release.pub)"
VPS_IPV4=203.0.113.10
SECONDARY_NS="ns2.example.invalid"
SECONDARY_AXFR_IPS="192.0.2.53"
EOF
if ! bash /src/deploy/setup-vps.sh --config /root/vps.env --yes >/root/setup.log 2>&1; then
	tail -n 40 /root/setup.log
	echo "FAIL setup-vps.sh"
	exit 1
fi
echo "ok   setup-vps.sh"
install -m 600 /work/admin /root/admin
install -m 600 /work/deploy /root/deploy
install -m 600 /work/manual /root/manual
for f in /etc/ssh/ssh_host_*_key.pub; do echo "127.0.0.1 $(cut -d' ' -f1,2 "$f")"; done >/root/known_hosts
SSH=(ssh -o UserKnownHostsFile=/root/known_hosts -o StrictHostKeyChecking=yes -o BatchMode=yes -o IdentitiesOnly=yes)
# deploy <version> [binary] [ssh key]: signed header + binary.
deploy() {
	local bin=${2:-/work/yomi-connect-$1}
	{ printf '%s %s %s\n' "$1" "$(sha256sum "$bin" | cut -d' ' -f1)" "$(base64 -w0 <"$bin.sig")"; cat "$bin"; } |
		"${SSH[@]}" -i "${3:-/root/deploy}" deploy@127.0.0.1 yomi-connect-activate
}
health() { curl -fsS 127.0.0.1:8080/healthz; }

check "all units are healthy" bash -c '! systemctl --failed --no-legend | grep -q .'
check "admin can log in and sudo" "${SSH[@]}" -i /root/admin alice@127.0.0.1 sudo -n true
check "root cannot log in" bash -c "! ${SSH[*]} -i /root/admin root@127.0.0.1 true 2>/dev/null"
check "deploy key gets no shell" bash -c "! ${SSH[*]} -i /root/deploy deploy@127.0.0.1 id </dev/null 2>/dev/null"
check "deploy v1.0.0" deploy v1.0.0
check "healthz reports v1.0.0" bash -c 'curl -fsS 127.0.0.1:8080/healthz | grep -q "\"version\":\"v1.0.0\""'
check "deploy v1.1.0" deploy v1.1.0
check "healthz reports v1.1.0" bash -c 'curl -fsS 127.0.0.1:8080/healthz | grep -q "\"version\":\"v1.1.0\""'
check "deploy v1.1.0 with the manual deploy key" deploy v1.1.0 /work/yomi-connect-v1.1.0 /root/manual
check "mismatching version is refused" bash -c "! { printf 'v9.0.0 %s %s\n' \$(sha256sum /work/yomi-connect-v1.1.0 | cut -d' ' -f1) \$(base64 -w0 </work/yomi-connect-v1.1.0.sig); cat /work/yomi-connect-v1.1.0; } | ${SSH[*]} -i /root/deploy deploy@127.0.0.1 x 2>/dev/null"
check "unsigned release is refused" bash -c "! { printf 'v9.0.1 %s\n' \$(sha256sum /work/yomi-connect-v1.1.0 | cut -d' ' -f1); cat /work/yomi-connect-v1.1.0; } | ${SSH[*]} -i /root/deploy deploy@127.0.0.1 x 2>/dev/null"
check "release signed by an unknown key is refused" bash -c "! { printf 'v1.1.0 %s %s\n' \$(sha256sum /work/unknown-signer | cut -d' ' -f1) \$(base64 -w0 </work/unknown-signer.sig); cat /work/unknown-signer; } | ${SSH[*]} -i /root/deploy deploy@127.0.0.1 x 2>/dev/null"
check "the version probe ran in a sandboxed transient unit" bash -c "journalctl --no-pager -o cat | grep -q 'yomi-connect-probe-'"
check "Caddy's admin API is a unix socket, port 2019 is closed" bash -c "[[ -S /run/caddy/admin.sock ]] && ! curl -s -o /dev/null --max-time 2 http://127.0.0.1:2019/config/"
check "caddy reload works with the admin socket" systemctl reload caddy
check "yomi-connect cannot reach private networks" bash -c "systemctl show -p IPAddressDeny --value yomi-connect | grep -q 192.168.0.0/16"
check "admin can switch back" "${SSH[@]}" -i /root/admin alice@127.0.0.1 sudo yomi-connect-activate --switch v1.0.0
check "healthz reports v1.0.0 again" bash -c 'curl -fsS 127.0.0.1:8080/healthz | grep -q "\"version\":\"v1.0.0\""'
check "service runs as yomi-connect" bash -c '[[ $(systemctl show -p User --value yomi-connect) == yomi-connect ]]'
check "backup unit" systemctl start yomi-connect-backup.service
check "backup files" bash -c 'ls /var/backups/yomi-connect/*/pdns.sqlite3.gz /var/backups/yomi-connect/*/yomi-connect.sqlite3.gz >/dev/null'
pid=$(systemctl show -p MainPID --value yomi-connect)
kill -STOP "$pid"
for _ in 1 2 3; do systemctl start yomi-connect-watchdog.service; done
sleep 3
check "watchdog restarted a hung yomi-connect" bash -c "[[ \$(systemctl show -p MainPID --value yomi-connect) != $pid ]] && curl -fsS 127.0.0.1:8080/healthz >/dev/null"
check "second setup run changes nothing" bash -c '! bash /src/deploy/setup-vps.sh --config /root/vps.env --yes 2>&1 | grep "wrote "'
check "re-run as the admin via sudo over SSH" bash -c "${SSH[*]} -n -i /root/admin alice@127.0.0.1 sudo bash /src/deploy/setup-vps.sh --config /root/vps.env --yes >/root/rerun.log 2>&1"
check "re-run as admin kept SSH open in ufw" bash -c "ufw status | grep -q '^22/tcp .*ALLOW'"
systemd-analyze security yomi-connect.service 2>/dev/null | tail -n 1
if ((failures)); then
	journalctl -u yomi-connect -n 20 --no-pager -o cat
	echo "$failures check(s) FAILED"
	exit 1
fi
echo "all e2e checks passed"
INSIDE
docker exec "$name" bash /work/inside.sh
