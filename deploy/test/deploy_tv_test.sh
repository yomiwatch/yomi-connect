#!/usr/bin/env bash
# Tests for deploy/deploy-tv.sh: argument handling, the release helper that
# runs on the VPS (unpacking, refused archives, switch, list, pruning) and a
# whole deploy through stand-ins for ssh, sudo and curl that run locally.
# Needs root (the helper chowns to root), as in deploy/test/run.sh's container.
# shellcheck source=deploy/test/lib.sh
source "$(dirname "$0")/lib.sh"
# shellcheck source=deploy/deploy-tv.sh
source "$DEPLOY_DIR/deploy-tv.sh"

if ((EUID != 0)); then
	echo "  (not root; deploy-tv.sh tests skipped)"
	exit 0
fi

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

helper_script >"$WORK/helper.sh"
export YOMI_TV_ROOT=$WORK/www
mkdir -p "$YOMI_TV_ROOT/releases"
SCRIPT=$DEPLOY_DIR/deploy-tv.sh

# helper <args...>: runs the VPS helper; sets OUT and RC.
helper() {
	RC=0
	OUT=$(bash "$WORK/helper.sh" "$@" 2>&1) || RC=$?
}

# A build like vite's: index.html plus hashed assets, owned by someone else,
# with modes that must not survive.
mkdir -p "$WORK/dist/assets"
printf '<!doctype html><script src="./assets/index-abc.js"></script>\n' >"$WORK/dist/index.html"
printf 'console.log(1)\n' >"$WORK/dist/assets/index-abc.js"
chmod 0600 "$WORK/dist/index.html"
chmod 0700 "$WORK/dist/assets"
tar -czf "$WORK/good.tgz" --owner=1234 --group=1234 -C "$WORK/dist" .

test_case "helper: without the releases directory it points at setup-vps.sh"
YOMI_TV_ROOT=$WORK/none helper list
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "TV_APP_HOST"

test_case "helper: install unpacks as root with fixed modes and switches current"
helper list
assert_contains "$OUT" "no releases yet"
helper install "$WORK/good.tgz" v1
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "current -> releases/v1"
assert_eq "releases/v1" "$(readlink "$YOMI_TV_ROOT/current")" "current symlink (relative)"
assert_eq "644 root:root" "$(stat -c '%a %U:%G' "$YOMI_TV_ROOT/current/index.html")" "index.html"
assert_eq "755 root:root" "$(stat -c '%a %U:%G' "$YOMI_TV_ROOT/current/assets")" "assets/"
assert_eq "644 root:root" "$(stat -c '%a %U:%G' "$YOMI_TV_ROOT/current/assets/index-abc.js")" "asset"
assert_eq "755" "$(stat -c '%a' "$YOMI_TV_ROOT/releases/v1")" "release directory"
assert_eq "" "$(find "$YOMI_TV_ROOT/releases" -name '.*')" "leftover temporary directories"

test_case "helper: an existing version is not overwritten"
helper install "$WORK/good.tgz" v1
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "already exists"

test_case "helper: invalid versions are refused"
for v in "" ../x a/b .hidden "-x" "a b"; do
	helper install "$WORK/good.tgz" "$v"
	assert_eq 1 "$RC" "exit code for version '$v'"
	assert_contains "$OUT" "invalid version" "output for version '$v'"
done
helper switch ../releases
assert_eq 1 "$RC" "exit code for switch ../releases"

# releases: the installed release names, sorted, on one line.
releases() { (cd "$YOMI_TV_ROOT/releases" && echo *); }

# refused <archive> <message part>: the install fails and leaves nothing behind.
refused() {
	helper install "$1" bad
	assert_eq 1 "$RC" "exit code for $(basename "$1")"
	assert_contains "$OUT" "$2" "output for $(basename "$1")"
	assert_file_missing "$YOMI_TV_ROOT/releases/bad"
	assert_eq "releases/v1" "$(readlink "$YOMI_TV_ROOT/current")" "current after $(basename "$1")"
}

test_case "helper: unsafe or broken archives are refused"
tar -czPf "$WORK/absolute.tgz" "$WORK/dist/index.html"
refused "$WORK/absolute.tgz" "absolute path"
tar -czPf "$WORK/dotdot.tgz" -C "$WORK/dist" --transform 's,^,../,' index.html
refused "$WORK/dotdot.tgz" "'..'"
tar -czPf "$WORK/dotdot2.tgz" -C "$WORK/dist" --transform 's,^,assets/../../,' index.html
refused "$WORK/dotdot2.tgz" "'..'"
cp -a "$WORK/dist" "$WORK/sym" && ln -s /etc/shadow "$WORK/sym/assets/x.js"
tar -czf "$WORK/symlink.tgz" -C "$WORK/sym" .
refused "$WORK/symlink.tgz" "no links"
cp -a "$WORK/dist" "$WORK/hard" && ln "$WORK/hard/index.html" "$WORK/hard/assets/copy.html"
tar -czf "$WORK/hardlink.tgz" -C "$WORK/hard" .
refused "$WORK/hardlink.tgz" "no links"
tar -czf "$WORK/noindex.tgz" -C "$WORK/dist" assets
refused "$WORK/noindex.tgz" "no index.html"
printf 'not a tar\n' >"$WORK/plain.tgz"
refused "$WORK/plain.tgz" "not a gzipped tar"
refused "$WORK/missing.tgz" "no archive"

test_case "helper: switch, list and keeping the last 5 releases plus the previous one"
for v in v2 v3 v4 v5 v6 v7; do
	helper install "$WORK/good.tgz" "$v"
	assert_eq 0 "$RC" "install $v"
done
assert_eq "v3 v4 v5 v6 v7" "$(releases)" "releases after 7 installs"
helper switch v3
assert_eq 0 "$RC" "exit code"
assert_eq "releases/v3" "$(readlink "$YOMI_TV_ROOT/current")" "current after the switch"
helper list
assert_contains "$OUT" "* v3 "
assert_contains "$OUT" "  v7 "
assert_eq "v7" "$(head -n 1 <<<"$OUT" | awk '{print $1}')" "newest first"
helper install "$WORK/good.tgz" v8
# v3 is older than the 5 newest but was live until now: kept for a rollback.
assert_eq "v3 v4 v5 v6 v7 v8" "$(releases)" "releases after a rollback and a deploy"
helper switch v1
assert_eq 1 "$RC" "exit code for a removed release"
assert_contains "$OUT" "no release v1"

test_case "helper: a running deploy blocks a second one"
exec 8>"$YOMI_TV_ROOT/.lock"
flock 8
helper switch v8
assert_eq 1 "$RC" "exit code while locked"
assert_contains "$OUT" "another deploy-tv.sh is running"
exec 8>&-

# ---- deploy-tv.sh itself --------------------------------------------------
mkdir -p "$WORK/bin"
# ssh: logs its arguments, ignores the options and runs the command here.
cat >"$WORK/bin/ssh" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$FAKE_LOG"
while (($#)); do
	case $1 in
	-o | -p | -i) shift 2 ;;
	-O) exit 0 ;;
	-t | -T) shift ;;
	*) shift; break ;;
	esac
done
exec bash -c "$*"
EOF
# sudo: we are root already; keeps the environment (YOMI_TV_ROOT).
printf '#!/usr/bin/env bash\nexec "$@"\n' >"$WORK/bin/sudo"
# curl: "serves" the live index.html and logs its arguments.
cat >"$WORK/bin/curl" <<'EOF'
#!/usr/bin/env bash
printf 'curl %s\n' "$*" >>"$FAKE_LOG"
while (($#)); do
	case $1 in -o) out=$2; shift 2 ;; *) shift ;; esac
done
cp "$YOMI_TV_ROOT/current/index.html" "$out"
EOF
chmod +x "$WORK/bin/"*
export FAKE_LOG=$WORK/fake.log
printf '203.0.113.10 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJr655MOQI4qusNuXmpu2jZc0s1BmTRJLaqDh0MzCDvQ\n' >"$WORK/known_hosts"

# deploy_tv <args...>: runs deploy-tv.sh with the stand-ins; sets OUT and RC.
deploy_tv() {
	RC=0
	: >"$FAKE_LOG"
	OUT=$(PATH="$WORK/bin:$PATH" YOMI_KNOWN_HOSTS="$WORK/known_hosts" bash "$SCRIPT" "$@" 2>&1 </dev/null) || RC=$?
}

# bad_args "<message part>" <args...>: exits 2 with the message, before any SSH.
bad_args() {
	local want=$1
	shift
	deploy_tv "$@"
	assert_eq 2 "$RC" "exit code for: $*"
	assert_contains "$OUT" "$want" "output for: $*"
	assert_eq "" "$(cat "$FAKE_LOG")" "ssh calls for: $*"
}

test_case "deploy-tv.sh: bad arguments are refused before connecting"
bad_args "--host is required" --dist "$WORK/dist"
bad_args "unknown option" --host 203.0.113.10 --bogus
bad_args "--host must be" --host "-oProxyCommand=x"
bad_args "--port must be a number" --host 203.0.113.10 --port 22x
bad_args "--user must be" --host 203.0.113.10 --user "Bob"
bad_args "--site must be" --host 203.0.113.10 --site "https://tv-app.yomi.watch"
bad_args "exclude each other" --host 203.0.113.10 --list --switch v1
bad_args "invalid version" --host 203.0.113.10 --switch ../v1
bad_args "--build only goes with a deploy" --host 203.0.113.10 --list --build
bad_args "SSH key" --host 203.0.113.10 --identity "$WORK/nokey"
bad_args "dist directory" --host 203.0.113.10 --user alice --dist "$WORK/nodist"
mkdir -p "$WORK/empty-dist"
bad_args "has no index.html" --host 203.0.113.10 --user alice --dist "$WORK/empty-dist"
bad_args "does not match" --host 203.0.113.10 --user alice --dist "$WORK/dist" --version "a/b"
RC=0
OUT=$(PATH="$WORK/bin:$PATH" YOMI_KNOWN_HOSTS="$WORK/missing" bash "$SCRIPT" --host 203.0.113.10 2>&1) || RC=$?
assert_eq 2 "$RC" "exit code without known_hosts"
assert_contains "$OUT" "VPS_KNOWN_HOSTS"

test_case "deploy-tv.sh: a deploy installs, switches and checks the site"
deploy_tv --host 203.0.113.10 --user alice --dist "$WORK/dist" --version v9 --site tv-app.yomi.watch
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
assert_contains "$OUT" "current -> releases/v9"
assert_contains "$OUT" "is live at https://tv-app.yomi.watch/"
assert_eq "releases/v9" "$(readlink "$YOMI_TV_ROOT/current")" "current"
assert_eq "$(cat "$WORK/dist/index.html")" "$(cat "$YOMI_TV_ROOT/current/index.html")" "deployed index.html"
log=$(cat "$FAKE_LOG")
assert_contains "$log" "StrictHostKeyChecking=yes"
assert_contains "$log" "UserKnownHostsFile=$WORK/known_hosts"
assert_contains "$log" "alice@203.0.113.10"
assert_contains "$log" "sudo bash /tmp/yomi-tv-deploy."
assert_contains "$log" "--resolve tv-app.yomi.watch:443:203.0.113.10 "
assert_eq "" "$(find /tmp -maxdepth 1 -name 'yomi-tv-deploy.*')" "remote temporary directories"

test_case "deploy-tv.sh: the default version is the time (no git checkout)"
deploy_tv --host 203.0.113.10 --user alice --dist "$WORK/dist"
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
assert_contains "$OUT" "no --site"
[[ $(readlink "$YOMI_TV_ROOT/current") =~ ^releases/[0-9]{8}T[0-9]{6}Z$ ]] ||
	fail_test "default version: current is $(readlink "$YOMI_TV_ROOT/current")"
if command -v git >/dev/null 2>&1; then
	cp -a "$WORK/dist" "$WORK/app" && mkdir "$WORK/app/dist" && mv "$WORK/app/index.html" "$WORK/app/assets" "$WORK/app/dist/"
	git -C "$WORK/app" init -q && git -C "$WORK/app" -c user.name=t -c user.email=t@t commit -q --allow-empty -m x
	deploy_tv --host 203.0.113.10 --user alice --dist "$WORK/app/dist"
	[[ $(readlink "$YOMI_TV_ROOT/current") =~ ^releases/[0-9]{8}T[0-9]{6}Z-[0-9a-f]{7,}$ ]] ||
		fail_test "default version with git: current is $(readlink "$YOMI_TV_ROOT/current")"
fi

test_case "deploy-tv.sh: --list and --switch (rollback)"
deploy_tv --host 203.0.113.10 --user alice --list
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "  v9 "
assert_not_contains "$(cat "$FAKE_LOG")" "sudo bash" "ssh calls for --list"
deploy_tv --host 203.0.113.10 --user alice --switch v9
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
assert_eq "releases/v9" "$(readlink "$YOMI_TV_ROOT/current")" "current after --switch"
deploy_tv --host 203.0.113.10 --user alice --switch v404
assert_eq 1 "$RC" "exit code for an unknown release"
assert_contains "$OUT" "no release v404"

test_case "deploy-tv.sh: a site that serves something else fails the deploy"
# shellcheck disable=SC2016 # literal script
printf '#!/usr/bin/env bash\nprintf "old" >"${@: -2:1}"\n' >"$WORK/bin/curl"
deploy_tv --host 203.0.113.10 --user alice --dist "$WORK/dist" --version v10 --site tv-app.yomi.watch
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "does not serve the index.html just deployed"

finish
