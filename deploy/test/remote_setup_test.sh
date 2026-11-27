#!/usr/bin/env bash
# Tests for deploy/remote-setup.sh through a stand-in for ssh: the copy step
# runs here, in a temporary home directory standing in for the VPS's; the
# setup step (ssh -t) is only logged.
# shellcheck source=deploy/test/lib.sh
source "$(dirname "$0")/lib.sh"

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
# A copy of deploy/, so a test can put files next to the scripts.
cp -R "$DEPLOY_DIR" "$WORK/deploy"
rm -f "$WORK/deploy/"*.env
SCRIPT=$WORK/deploy/remote-setup.sh
REMOTE=$WORK/home
export FAKE_LOG=$WORK/ssh.log REMOTE

mkdir -p "$WORK/bin" "$REMOTE"
cat >"$WORK/bin/ssh" <<'EOF'
#!/usr/bin/env bash
tty=0 opts=""
while (($#)); do
	case $1 in
	-p | -i) opts+="$1 $2 "; shift 2 ;;
	-t) tty=1; shift ;;
	*) dest=$1; shift; break ;;
	esac
done
if ((tty)); then
	printf 'RUN %s%s %s\n' "$opts" "$dest" "$*" >>"$FAKE_LOG"
else
	printf 'COPY %s%s\n' "$opts" "$dest" >>"$FAKE_LOG"
	cd "$REMOTE" && exec bash -c "$*"
fi
EOF
chmod +x "$WORK/bin/ssh"
export PATH="$WORK/bin:$PATH"

ADMIN_KEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJr655MOQI4qusNuXmpu2jZc0s1BmTRJLaqDh0MzCDvQ test-admin"
ssh-keygen -q -t ed25519 -N '' -C release-ci -f "$WORK/release-ci"
cat >"$WORK/vps.env" <<EOF
ADMIN_USER=alice
ADMIN_SSH_KEY="$ADMIN_KEY"
RELEASE_SIGNING_PUBKEYS="$(cat "$WORK/release-ci.pub")"
VPS_IPV4=203.0.113.10
TSIG_SECRET=c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0
EOF
cat >"$WORK/secondary.env" <<EOF
ADMIN_USER=bob
ADMIN_SSH_KEY="$ADMIN_KEY"
VPS_IPV4=198.51.100.20
PRIMARY_IPS=203.0.113.10
TSIG_SECRET=c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0
EOF
chmod 600 "$WORK/vps.env" "$WORK/secondary.env"

# go [args...]: runs the script; sets OUT and RC.
go() {
	: >"$FAKE_LOG"
	RC=0
	OUT=$(bash "$SCRIPT" "$@" 2>&1) || RC=$?
}

test_case "primary: a re-run replaces the old copy, also a nested one"
mkdir -p "$REMOTE/yomi-connect-deploy/deploy"
echo old >"$REMOTE/yomi-connect-deploy/stale.sh"
echo old >"$REMOTE/yomi-connect-deploy/vps.env"
go --config "$WORK/vps.env"
assert_eq 0 "$RC" "exit code: $OUT"
d=$REMOTE/yomi-connect-deploy
assert_file_missing "$d/stale.sh"
assert_file_missing "$d/deploy"
assert_file_missing "$d.new"
for f in setup-vps.sh activate.sh backup.sh watchdog.sh tv-activate.sh files/pdns.conf.tmpl vps.env; do
	assert_file_exists "$d/$f"
done
assert_file_missing "$d/test"
assert_eq "$(cat "$WORK/vps.env")" "$(cat "$d/vps.env")" "copied vps.env"
assert_eq "700" "$(stat -c %a "$d")" "directory mode"
assert_eq "600" "$(stat -c %a "$d/vps.env")" "vps.env mode"
assert_contains "$(cat "$FAKE_LOG")" "COPY alice@203.0.113.10"
assert_contains "$(cat "$FAKE_LOG")" "RUN alice@203.0.113.10 sudo bash yomi-connect-deploy/setup-vps.sh"

test_case "primary: other *.env files next to the config are not copied"
echo 'TSIG_SECRET=other' >"$WORK/deploy/secondary.env"
echo 'TSIG_SECRET=other' >"$WORK/deploy/old.env"
go --config "$WORK/vps.env"
assert_eq 0 "$RC" "exit code"
assert_file_missing "$d/old.env"
assert_file_missing "$d/secondary.env"
rm -f "$WORK/deploy/secondary.env" "$WORK/deploy/old.env"

test_case "root on a fresh VPS: no sudo; --yes, --port and --identity are passed on"
go --config "$WORK/vps.env" --user root --yes --port 2222 --identity "$WORK/id"
assert_eq 0 "$RC" "exit code"
assert_contains "$(cat "$FAKE_LOG")" "COPY -p 2222 -i $WORK/id root@203.0.113.10"
assert_contains "$(cat "$FAKE_LOG")" "RUN -p 2222 -i $WORK/id root@203.0.113.10 bash yomi-connect-deploy/setup-vps.sh --yes"
assert_not_contains "$(cat "$FAKE_LOG")" "sudo"

test_case "--host overrides VPS_IPV4"
go --config "$WORK/vps.env" --host vps.example.org
assert_contains "$(cat "$FAKE_LOG")" "RUN alice@vps.example.org sudo bash"

test_case "secondary: only what setup-secondary.sh needs, as secondary.env"
mkdir -p "$REMOTE/yomi-secondary"
echo old >"$REMOTE/yomi-secondary/stale"
go --secondary --config "$WORK/secondary.env"
assert_eq 0 "$RC" "exit code: $OUT"
s=$REMOTE/yomi-secondary
assert_eq "files secondary.env setup-secondary.sh setup-vps.sh" "$(find "$s" -mindepth 1 -maxdepth 1 -printf '%f\n' | sort | tr '\n' ' ' | sed 's/ $//')" "copied files"
assert_eq "$(cat "$WORK/secondary.env")" "$(cat "$s/secondary.env")" "copied secondary.env"
assert_contains "$(cat "$FAKE_LOG")" "RUN bob@198.51.100.20 sudo bash yomi-secondary/setup-secondary.sh"

test_case "an invalid config stops before anything is copied"
sed 's/^VPS_IPV4=.*/VPS_IPV4=10.0.0.1/' "$WORK/vps.env" >"$WORK/bad.env"
chmod 600 "$WORK/bad.env"
go --config "$WORK/bad.env"
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "nothing was copied"
assert_eq "" "$(cat "$FAKE_LOG")" "ssh calls"

test_case "a missing config names the example"
go --secondary --config "$WORK/missing.env"
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "copy deploy/secondary.env.example to deploy/secondary.env"
assert_eq "" "$(cat "$FAKE_LOG")" "ssh calls"

test_case "the copied scripts run there: --check with the copied config"
RC=0
OUT=$(bash "$REMOTE/yomi-secondary/setup-secondary.sh" --check 2>&1) || RC=$?
assert_eq 0 "$RC" "exit code: $OUT"
assert_contains "$OUT" "yomi-secondary/secondary.env"

test_case "unknown options are refused"
go --frobnicate
assert_eq 2 "$RC" "exit code"

finish
