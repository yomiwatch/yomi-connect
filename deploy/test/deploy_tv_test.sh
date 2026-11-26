#!/usr/bin/env bash
# Tests for deploy/deploy-tv.sh: argument handling, the default version, and
# whole deploys through a stand-in for ssh that runs deploy/tv-activate.sh
# locally (against a temporary root, with a fake curl as Caddy) — the same
# forced command as on the VPS. --list and --switch go to the admin with sudo.
# shellcheck source=deploy/test/lib.sh
source "$(dirname "$0")/lib.sh"

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
SCRIPT=$DEPLOY_DIR/deploy-tv.sh

# The VPS side: a root with the signers file and the TV app config.
export YOMI_TV_ACTIVATE_ROOT=$WORK/vps YOMI_TV_ACTIVATE_CHECK_TIMEOUT=1
mkdir -p "$WORK/vps/var/www/yomi-tv/releases" "$WORK/vps/run" "$WORK/vps/etc/yomi-connect"
printf 'TV_APP_HOST=tv-app.yomi.watch\n' >"$WORK/vps/etc/yomi-connect/tv-app.conf"
ssh-keygen -q -t ed25519 -N '' -C release-owner -f "$WORK/signing"
ssh-keygen -q -t ed25519 -N '' -C yomi-tv-manual-deploy -f "$WORK/deploy-key"
printf 'release-owner namespaces="yomi-tv-release" %s\n' "$(cut -d' ' -f1,2 "$WORK/signing.pub")" \
	>"$WORK/vps/etc/yomi-connect/tv-release-signers"
CURRENT=$WORK/vps/var/www/yomi-tv/current

mkdir -p "$WORK/bin"
# ssh: logs its arguments and runs the remote command here, like the forced
# command (deploy-tv) or sudo (the admin) would on the VPS.
cat >"$WORK/bin/ssh" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$FAKE_LOG"
while ((\$#)); do
	case \$1 in
	-o | -p | -i) shift 2 ;;
	-t | -T) shift ;;
	*) dest=\$1; shift; break ;;
	esac
done
case "\$dest \$*" in
"deploy-tv@"*" yomi-tv-activate") exec bash "$DEPLOY_DIR/tv-activate.sh" ;;
*"@"*" sudo /usr/local/sbin/yomi-tv-activate "*) set -- \$*; shift 2; exec bash "$DEPLOY_DIR/tv-activate.sh" "\$@" </dev/null ;;
*) echo "fake ssh: unexpected \$dest \$*" >&2; exit 255 ;;
esac
EOF
cat >"$WORK/bin/curl" <<'EOF'
#!/usr/bin/env bash
while (($#)); do
	case $1 in -o) out=$2; shift 2 ;; *) shift ;; esac
done
cp "$YOMI_TV_ACTIVATE_ROOT/var/www/yomi-tv/current/index.html" "$out"
EOF
printf '#!/usr/bin/env bash\nexit 0\n' >"$WORK/bin/logger"
# npm: logs and "builds" dist/ in the current directory.
cat >"$WORK/bin/npm" <<'EOF'
#!/usr/bin/env bash
printf 'npm %s in %s\n' "$*" "$PWD" >>"$FAKE_LOG"
if [[ $* == "run build" ]]; then
	mkdir -p dist/assets
	printf '<!doctype html>built %s\n' "$(date +%s%N)" >dist/index.html
	printf 'x\n' >dist/assets/index-1.js
fi
EOF
chmod +x "$WORK/bin/"*
export FAKE_LOG=$WORK/fake.log
printf '203.0.113.10 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJr655MOQI4qusNuXmpu2jZc0s1BmTRJLaqDh0MzCDvQ\n' >"$WORK/known_hosts"

# A yomi-tv checkout with a build (dist/ is ignored, as in the repository).
TV=$WORK/yomi-tv
mkdir -p "$TV/dist/assets" "$TV/src"
printf '{\n  "name": "yomi-tv",\n  "version": "0.3.0",\n  "private": true\n}\n' >"$TV/package.json"
printf 'dist/\n' >"$TV/.gitignore"
printf 'x\n' >"$TV/src/main.ts"
printf '<!doctype html><script src="./assets/index-abc.js"></script>\n' >"$TV/dist/index.html"
printf 'console.log(1)\n' >"$TV/dist/assets/index-abc.js"
git -C "$TV" init -q
git -C "$TV" add -A
git -C "$TV" -c user.name=t -c user.email=t@t commit -q -m one

# deploy_tv <args...>: runs deploy-tv.sh with the stand-ins; sets OUT and RC.
deploy_tv() {
	RC=0
	: >"$FAKE_LOG"
	OUT=$(PATH="$WORK/bin:$PATH" YOMI_KNOWN_HOSTS="$WORK/known_hosts" YOMI_TV_DIR="$TV" \
		YOMI_TV_DEPLOY_IDENTITY="$WORK/deploy-key" YOMI_TV_SIGNING_KEY="$WORK/signing" \
		bash "$SCRIPT" "$@" 2>&1 </dev/null) || RC=$?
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

current() { basename "$(readlink "$CURRENT" 2>/dev/null)" 2>/dev/null || true; }

test_case "bad arguments are refused before connecting"
bad_args "--host is required" --version v1.0.0
bad_args "unknown option" --host 203.0.113.10 --bogus
bad_args "unknown option" --host 203.0.113.10 --site tv-app.yomi.watch
bad_args "--host must be" --host "-oProxyCommand=x"
bad_args "--port must be a number" --host 203.0.113.10 --port 22x
bad_args "--user must be" --host 203.0.113.10 --list --user "Bob"
bad_args "exclude each other" --host 203.0.113.10 --list --switch v1
bad_args "invalid version" --host 203.0.113.10 --switch ../v1
bad_args "invalid version" --host 203.0.113.10 --switch "v1;rm"
bad_args "only go with a deploy" --host 203.0.113.10 --list --build
bad_args "only go with a deploy" --host 203.0.113.10 --switch v1.0.0 --version v1.0.0
bad_args "SSH key" --host 203.0.113.10 --identity "$WORK/nokey"
bad_args "SSH key" --host 203.0.113.10 --list --admin-identity "$WORK/nokey"
bad_args "release signing key" --host 203.0.113.10 --signing-key "$WORK/nokey"
bad_args "yomi-tv checkout" --host 203.0.113.10 --tv-dir "$WORK/nowhere"
bad_args "does not match" --host 203.0.113.10 --version "a/b"
bad_args "does not match" --host 203.0.113.10 --version "20261126T190400Z-5217a6f"
RC=0
OUT=$(PATH="$WORK/bin:$PATH" YOMI_KNOWN_HOSTS="$WORK/missing" bash "$SCRIPT" --host 203.0.113.10 2>&1) || RC=$?
assert_eq 2 "$RC" "exit code without known_hosts"
assert_contains "$OUT" "VPS_KNOWN_HOSTS"

test_case "a deploy signs, streams to deploy-tv and the VPS activates it"
deploy_tv --host 203.0.113.10 --version v1.0.0
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
assert_contains "$OUT" "signature of v1.0.0 verified (signer: release-owner)"
assert_contains "$OUT" "done: v1.0.0 is live"
assert_eq v1.0.0 "$(current)" "current"
assert_eq "$(cat "$TV/dist/index.html")" "$(cat "$CURRENT/index.html")" "deployed index.html"
log=$(cat "$FAKE_LOG")
assert_contains "$log" "StrictHostKeyChecking=yes"
assert_contains "$log" "UserKnownHostsFile=$WORK/known_hosts"
assert_contains "$log" "-i $WORK/deploy-key -o IdentitiesOnly=yes deploy-tv@203.0.113.10 yomi-tv-activate"
assert_not_contains "$log" "sudo"

test_case "an existing version is refused by the VPS"
deploy_tv --host 203.0.113.10 --version v1.0.0
assert_eq 2 "$RC" "exit code"
assert_contains "$OUT" "already installed"

test_case "the default version: package.json version, commit and time without a tag"
deploy_tv --host 203.0.113.10
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
sha=$(git -C "$TV" rev-parse --short HEAD)
[[ $(current) =~ ^v0\.3\.0-g$sha\.manual\.[0-9]{8}T[0-9]{6}Z$ ]] || fail_test "default version without a tag: $(current)"

test_case "the default version: git describe with a tag"
git -C "$TV" tag v0.3.0
deploy_tv --host 203.0.113.10
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
[[ $(current) =~ ^v0\.3\.0-manual\.[0-9]{8}T[0-9]{6}Z$ ]] || fail_test "default version on a tag: $(current)"
printf 'y\n' >>"$TV/src/main.ts"
git -C "$TV" -c user.name=t -c user.email=t@t commit -q -am two
sleep 1
deploy_tv --host 203.0.113.10
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
[[ $(current) =~ ^v0\.3\.0-1\.g[0-9a-f]{7,}\.manual\.[0-9]{8}T[0-9]{6}Z$ ]] || fail_test "default version after a tag: $(current)"

test_case "a dirty checkout is refused unless --force-dirty"
printf 'z\n' >>"$TV/src/main.ts"
deploy_tv --host 203.0.113.10 --version v1.1.0
assert_eq 2 "$RC" "exit code"
assert_contains "$OUT" "uncommitted or untracked changes"
assert_eq "" "$(cat "$FAKE_LOG")" "ssh calls"
sleep 1
deploy_tv --host 203.0.113.10 --force-dirty
assert_eq 0 "$RC" "exit code with --force-dirty"$'\n'"$OUT"
assert_contains "$OUT" "WARNING: deploying a yomi-tv working tree with uncommitted changes"
[[ $(current) =~ ^v0\.3\.0-1\.g[0-9a-f]{7,}\.dirty\.manual\. ]] || fail_test "dirty version: $(current)"
git -C "$TV" checkout -q -- src/main.ts

test_case "--build runs the tests and the build in the checkout first"
deploy_tv --host 203.0.113.10 --build --version v1.2.0
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
log=$(cat "$FAKE_LOG")
assert_contains "$log" "npm test in $TV"
assert_contains "$log" "npm run build in $TV"
[[ $log == *"npm test"*"npm run build"* ]] || fail_test "npm test must run before the build"
assert_contains "$(cat "$CURRENT/index.html")" "built "
deploy_tv --host 203.0.113.10 --build --skip-tests --version v1.2.1
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
assert_not_contains "$(cat "$FAKE_LOG")" "npm test"

test_case "a dist with a symlink is refused before signing"
ln -s index.html "$TV/dist/link.html"
deploy_tv --host 203.0.113.10 --version v1.3.0
assert_eq 2 "$RC" "exit code"
assert_contains "$OUT" "links?"
rm "$TV/dist/link.html"

test_case "no dist: a hint to build"
mv "$TV/dist" "$WORK/dist.away"
deploy_tv --host 203.0.113.10 --version v1.3.0
assert_eq 2 "$RC" "exit code"
assert_contains "$OUT" "pass --build"
mv "$WORK/dist.away" "$TV/dist"

test_case "--list and --switch go to the admin with sudo"
deploy_tv --host 203.0.113.10 --list --user alice --admin-identity "$WORK/deploy-key.pub"
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
assert_contains "$OUT" "* v1.2.1"
assert_contains "$OUT" "  v1.2.0"
log=$(cat "$FAKE_LOG")
assert_contains "$log" "alice@203.0.113.10 sudo /usr/local/sbin/yomi-tv-activate --list"
assert_contains "$log" "-i $WORK/deploy-key.pub -o IdentitiesOnly=yes"
deploy_tv --host 203.0.113.10 --switch v1.2.0 --user alice
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
assert_eq v1.2.0 "$(current)" "current after --switch"
assert_contains "$(cat "$FAKE_LOG")" "alice@203.0.113.10 sudo /usr/local/sbin/yomi-tv-activate --switch v1.2.0"
deploy_tv --host 203.0.113.10 --switch v4.0.4 --user alice
assert_eq 2 "$RC" "exit code for an unknown release"
assert_contains "$OUT" "not installed"

test_case "the ssh-agent form: a .pub signing key"
if command -v ssh-agent >/dev/null 2>&1; then
	agent=$(ssh-agent -s)
	(
		eval "$agent" >/dev/null
		ssh-add -q "$WORK/signing" 2>/dev/null
		PATH="$WORK/bin:$PATH" YOMI_KNOWN_HOSTS="$WORK/known_hosts" YOMI_TV_DIR="$TV" \
			bash "$SCRIPT" --host 203.0.113.10 --identity "$WORK/deploy-key" --signing-key "$WORK/signing.pub" \
			--version v1.4.0 </dev/null >"$WORK/agent.out" 2>&1
		rc=$?
		ssh-agent -k >/dev/null 2>&1 || true
		exit "$rc"
	) && RC=0 || RC=$?
	assert_eq 0 "$RC" "exit code"$'\n'"$(cat "$WORK/agent.out")"
	assert_eq v1.4.0 "$(current)" "current"
else
	echo "  (ssh-agent not available; skipped)"
fi

finish
