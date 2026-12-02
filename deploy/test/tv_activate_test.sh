#!/usr/bin/env bash
# Tests for deploy/tv-activate.sh against a temporary root with fake curl and
# logger. The fake curl "is Caddy": it serves current/index.html of the
# temporary root, unless $ROOT/caddy-broken exists. Releases are packed with
# tv_pack.sh's pack_dist (yomi-tv's format) and signed with throwaway keys listed in the
# root's etc/yomi-connect/tv-release-signers. Runs as root (the container of
# deploy/test/run.sh) or not (CI; the chown to root is then skipped).
# shellcheck source=deploy/test/lib.sh
source "$(dirname "$0")/lib.sh"
# shellcheck source=deploy/test/tv_pack.sh
source "$DEPLOY_DIR/test/tv_pack.sh"

ACTIVATE="$DEPLOY_DIR/tv-activate.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

FAKEBIN="$WORK/fakebin"
mkdir -p "$FAKEBIN"
cat >"$FAKEBIN/curl" <<'EOF'
#!/usr/bin/env bash
printf 'curl %s\n' "$*" >>"$YOMI_TV_ACTIVATE_ROOT/calls"
out=""
while (($#)); do
	case $1 in -o) out=$2; shift 2 ;; *) shift ;; esac
done
index="$YOMI_TV_ACTIVATE_ROOT/var/www/yomi-tv/current/index.html"
if [[ -e $YOMI_TV_ACTIVATE_ROOT/caddy-broken || ! -f $index ]]; then
	echo "curl: (22) The requested URL returned error: 404" >&2
	exit 22
fi
cp "$index" "$out"
EOF
printf '#!/usr/bin/env bash\nexit 0\n' >"$FAKEBIN/logger"
chmod +x "$FAKEBIN"/*

NAMESPACE=yomi-tv-release
ssh-keygen -q -t ed25519 -N '' -C yomi-tv-release-ci -f "$WORK/signer"
ssh-keygen -q -t ed25519 -N '' -C release-owner -f "$WORK/signer2"
ssh-keygen -q -t ed25519 -N '' -C stranger -f "$WORK/stranger"

signers_line() { printf '%s namespaces="%s" %s\n' "$1" "$NAMESPACE" "$(cut -d' ' -f1,2 "$2")"; }

new_root() {
	ROOT="$WORK/root.$RANDOM$RANDOM"
	mkdir -p "$ROOT/var/www/yomi-tv/releases" "$ROOT/run" "$ROOT/etc/yomi-connect"
	signers_line yomi-tv-release-ci "$WORK/signer.pub" >"$ROOT/etc/yomi-connect/tv-release-signers"
	signers_line release-owner "$WORK/signer2.pub" >>"$ROOT/etc/yomi-connect/tv-release-signers"
	chmod 0644 "$ROOT/etc/yomi-connect/tv-release-signers"
	printf '# test\nTV_APP_HOST=tv-app.yomi.watch\n' >"$ROOT/etc/yomi-connect/tv-app.conf"
}
REL() { printf '%s' "$ROOT/var/www/yomi-tv/releases"; }

# make_dist <dir> <marker>: a build like vite's, with modes that must not survive.
make_dist() {
	rm -rf "$1"
	mkdir -p "$1/assets"
	printf '<!doctype html><title>%s</title><script src="./assets/index-abc.js"></script>\n' "$2" >"$1/index.html"
	printf 'console.log("%s")\n' "$2" >"$1/assets/index-abc.js"
	chmod 0600 "$1/index.html"
	chmod 0700 "$1/assets"
}

# pack <dist> <out.tar.gz>
pack() {
	local w
	w=$(mktemp -d "$WORK/pack.XXXXXX")
	pack_dist "$1" "$2" "$w"
	rm -rf "$w"
}

# sign <file> [key] [namespace]: prints the header's signature field.
sign() {
	local f=$1 key=${2:-$WORK/signer} ns=${3:-$NAMESPACE}
	rm -f "$f.sig"
	ssh-keygen -q -Y sign -f "$key" -n "$ns" "$f" >/dev/null 2>&1 || { echo "signing failed" >&2; return 1; }
	base64 -w0 <"$f.sig"
}

# header <version> <tar.gz> [key] [namespace]
header() { printf '%s %s %s' "$1" "$(sha256sum "$2" | cut -d' ' -f1)" "$(sign "$2" "${3:-}" "${4:-}")"; }

# run_activate <header> <file> [args...]; sets OUT and RC.
run_activate() {
	local h=$1 f=$2
	shift 2
	RC=0
	OUT=$({ printf '%s\n' "$h"; cat "$f"; } |
		PATH="$FAKEBIN:$PATH" YOMI_TV_ACTIVATE_ROOT="$ROOT" YOMI_TV_ACTIVATE_CHECK_TIMEOUT=1 \
			bash "$ACTIVATE" "$@" 2>&1) || RC=$?
}

# deploy <version> [marker]: packs, signs and deploys a fresh dist.
deploy() {
	local tgz="$WORK/rel.$RANDOM.tar.gz"
	make_dist "$WORK/dist" "${2:-$1}"
	pack "$WORK/dist" "$tgz"
	run_activate "$(header "$1" "$tgz")" "$tgz"
}

admin() {
	RC=0
	OUT=$(PATH="$FAKEBIN:$PATH" YOMI_TV_ACTIVATE_ROOT="$ROOT" YOMI_TV_ACTIVATE_CHECK_TIMEOUT=1 \
		bash "$ACTIVATE" "$@" </dev/null 2>&1) || RC=$?
}

current() { basename "$(readlink "$ROOT/var/www/yomi-tv/current" 2>/dev/null)" 2>/dev/null || true; }
releases() { (cd "$(REL)" && echo *); }

no_leftovers() {
	local left
	left=$(find "$(REL)" -maxdepth 1 -name '.*')
	[[ -z $left ]] || fail_test "temporary files left behind: $left"
}

# refused <header> <file> <message part>: exit 2, nothing new installed, current unchanged.
refused() {
	local before_current before_releases
	before_current=$(current)
	before_releases=$(releases)
	run_activate "$1" "$2"
	assert_eq 2 "$RC" "exit code"$'\n'"$OUT"
	assert_contains "$OUT" "$3"
	assert_eq "$before_current" "$(current)" "current"
	assert_eq "$before_releases" "$(releases)" "releases"
	no_leftovers
}

test_case "pack_dist: deterministic archive, files and directories only"
make_dist "$WORK/dist" same
pack "$WORK/dist" "$WORK/a.tar.gz"
touch "$WORK/dist/index.html"
sleep 1
pack "$WORK/dist" "$WORK/b.tar.gz"
assert_eq "$(sha256sum <"$WORK/a.tar.gz")" "$(sha256sum <"$WORK/b.tar.gz")" "sha256 of two packs"
listing=$(tar -tvzf "$WORK/a.tar.gz")
assert_contains "$listing" "./index.html"
assert_contains "$listing" "./assets/index-abc.js"
assert_contains "$listing" "-rw-r--r-- 0/0"
assert_contains "$listing" "1980-01-01"

test_case "first deploy installs, switches and checks that Caddy serves it"
new_root
deploy v1.0.0
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
assert_eq v1.0.0 "$(current)" "current"
assert_eq "releases/v1.0.0" "$(readlink "$ROOT/var/www/yomi-tv/current")" "current symlink (relative)"
assert_contains "$OUT" "signature of v1.0.0 verified (signer: yomi-tv-release-ci)"
assert_contains "$OUT" "deployed v1.0.0"
assert_contains "$(cat "$ROOT/calls")" "--resolve tv-app.yomi.watch:443:127.0.0.1"
assert_contains "$(cat "$ROOT/calls")" "https://tv-app.yomi.watch/"
assert_eq "644" "$(stat -c '%a' "$(REL)/v1.0.0/index.html")" "index.html mode"
assert_eq "755" "$(stat -c '%a' "$(REL)/v1.0.0/assets")" "assets/ mode"
assert_eq "755" "$(stat -c '%a' "$(REL)/v1.0.0")" "release directory mode"
if ((EUID == 0)); then
	assert_eq "root:root" "$(stat -c '%U:%G' "$(REL)/v1.0.0/assets/index-abc.js")" "owner"
fi
# --touch: install time, not the archive's fixed 1980 time (Caddy's ETag).
(($(stat -c %Y "$(REL)/v1.0.0/index.html") > 1000000000)) || fail_test "index.html kept the archive's time"
no_leftovers

test_case "second deploy switches to the new version and keeps the first"
deploy v1.1.0
assert_eq 0 "$RC" "exit code"$'\n'"$OUT"
assert_eq v1.1.0 "$(current)" "current"
assert_eq "v1.0.0 v1.1.0" "$(releases)" "releases"
assert_contains "$OUT" "previous: v1.0.0"

test_case "an existing version is refused"
refused "$(make_dist "$WORK/d2" x && pack "$WORK/d2" "$WORK/x.tgz" && header v1.0.0 "$WORK/x.tgz")" "$WORK/x.tgz" "already installed"

test_case "a signature in Connect's namespace is refused"
make_dist "$WORK/d3" ns && pack "$WORK/d3" "$WORK/ns.tgz"
refused "$(header v2.0.0 "$WORK/ns.tgz" "$WORK/signer" yomi-connect-release)" "$WORK/ns.tgz" "signature check failed"

test_case "a key that is not in the signers file is refused"
refused "$(header v2.0.0 "$WORK/ns.tgz" "$WORK/stranger")" "$WORK/ns.tgz" "signature check failed"

test_case "a signers entry restricted to Connect's namespace does not count"
cp "$ROOT/etc/yomi-connect/tv-release-signers" "$WORK/signers.bak"
sed 's/namespaces="yomi-tv-release"/namespaces="yomi-connect-release"/' "$WORK/signers.bak" >"$ROOT/etc/yomi-connect/tv-release-signers"
refused "$(header v2.0.0 "$WORK/ns.tgz")" "$WORK/ns.tgz" "signature check failed"
cp "$WORK/signers.bak" "$ROOT/etc/yomi-connect/tv-release-signers"

test_case "a checksum mismatch is refused"
h=$(header v2.0.0 "$WORK/ns.tgz")
refused "v2.0.0 $(printf '0%.0s' {1..64}) ${h##* }" "$WORK/ns.tgz" "checksum mismatch"

test_case "a tampered archive (checksum fits, signature does not) is refused"
sig=$(sign "$WORK/ns.tgz")
cp "$WORK/ns.tgz" "$WORK/tampered.tgz"
printf 'x' >>"$WORK/tampered.tgz"
refused "v2.0.0 $(sha256sum "$WORK/tampered.tgz" | cut -d' ' -f1) $sig" "$WORK/tampered.tgz" "signature check failed"

test_case "unsigned and malformed headers are refused"
sha=$(sha256sum "$WORK/ns.tgz" | cut -d' ' -f1)
refused "v2.0.0 $sha" "$WORK/ns.tgz" "unsigned releases are refused"
refused "v2.0.0" "$WORK/ns.tgz" "malformed header"
refused "v2.0.0 $sha abc extra" "$WORK/ns.tgz" "malformed header"
refused "v2.0.0 $sha not*base64" "$WORK/ns.tgz" "invalid signature"
refused "v2.0.0 $sha $(printf 'hello' | base64)" "$WORK/ns.tgz" "not an armored SSH signature"

test_case "versions must look like Connect's (v1.2.3[-suffix])"
for v in 20261126T190400Z-5217a6f latest v1.2 ../v1.0.0 v1.0.0/x v1.0.0-a..b; do
	refused "$(header "$v" "$WORK/ns.tgz")" "$WORK/ns.tgz" "invalid version"
done

test_case "a missing, empty or writable signers file refuses every deploy"
mv "$ROOT/etc/yomi-connect/tv-release-signers" "$WORK/signers.keep"
refused "$(header v2.0.0 "$WORK/ns.tgz")" "$WORK/ns.tgz" "TV_RELEASE_SIGNING_PUBKEYS"
: >"$ROOT/etc/yomi-connect/tv-release-signers"
refused "$(header v2.0.0 "$WORK/ns.tgz")" "$WORK/ns.tgz" "missing or empty"
cp "$WORK/signers.keep" "$ROOT/etc/yomi-connect/tv-release-signers"
chmod 0666 "$ROOT/etc/yomi-connect/tv-release-signers"
refused "$(header v2.0.0 "$WORK/ns.tgz")" "$WORK/ns.tgz" "writable by group or others"
chmod 0644 "$ROOT/etc/yomi-connect/tv-release-signers"

test_case "without the TV app config every deploy is refused"
mv "$ROOT/etc/yomi-connect/tv-app.conf" "$WORK/tv-app.conf"
refused "$(header v2.0.0 "$WORK/ns.tgz")" "$WORK/ns.tgz" "TV_APP_HOST"
mv "$WORK/tv-app.conf" "$ROOT/etc/yomi-connect/tv-app.conf"

# bad_archive <tar.gz> <message part>: correctly signed, still refused.
bad_archive() { refused "$(header v3.0.0 "$1")" "$1" "$2"; }

test_case "unsafe archives are refused even when signed"
make_dist "$WORK/src" bad
tar -czPf "$WORK/absolute.tgz" "$WORK/src/index.html"
bad_archive "$WORK/absolute.tgz" "absolute path"
tar -czf "$WORK/dotdot.tgz" -C "$WORK/src" --transform 's,^,../,' index.html
bad_archive "$WORK/dotdot.tgz" "'..'"
tar -czf "$WORK/dotdot2.tgz" -C "$WORK/src" --transform 's,^,assets/../../,' index.html
bad_archive "$WORK/dotdot2.tgz" "'..'"
cp -a "$WORK/src" "$WORK/sym" && ln -s /etc/shadow "$WORK/sym/assets/x.js"
tar -czf "$WORK/symlink.tgz" -C "$WORK/sym" .
bad_archive "$WORK/symlink.tgz" "no symlinks"
rm -rf "$WORK/sym" && cp -a "$WORK/src" "$WORK/sym" && ln -s assets/index-abc.js "$WORK/sym/index.html.tmp" && rm "$WORK/sym/index.html" && mv "$WORK/sym/index.html.tmp" "$WORK/sym/index.html"
tar -czf "$WORK/symindex.tgz" -C "$WORK/sym" .
bad_archive "$WORK/symindex.tgz" "no symlinks"
cp -a "$WORK/src" "$WORK/hard" && ln "$WORK/hard/index.html" "$WORK/hard/assets/copy.html"
tar -czf "$WORK/hardlink.tgz" -C "$WORK/hard" .
bad_archive "$WORK/hardlink.tgz" "hard links"
if ((EUID == 0)); then
	mkdir -p "$WORK/dev" && cp "$WORK/src/index.html" "$WORK/dev/" && mknod "$WORK/dev/null" c 1 3
	tar -czf "$WORK/device.tgz" -C "$WORK/dev" .
	bad_archive "$WORK/device.tgz" "devices"
fi
tar -czf "$WORK/noindex.tgz" -C "$WORK/src" assets
bad_archive "$WORK/noindex.tgz" "no index.html"
mkdir -p "$WORK/nested/sub" && cp "$WORK/src/index.html" "$WORK/nested/sub/"
tar -czf "$WORK/nested.tgz" -C "$WORK/nested" .
bad_archive "$WORK/nested.tgz" "no index.html at its top level"
mkdir -p "$WORK/dirindex/index.html"
tar -czf "$WORK/dirindex.tgz" -C "$WORK/dirindex" .
bad_archive "$WORK/dirindex.tgz" "no index.html"
printf 'not a tar\n' >"$WORK/plain.tgz"
bad_archive "$WORK/plain.tgz" "not gzip"
printf 'not a tar\n' | gzip >"$WORK/gzip-only.tgz"
# GNU tar reads plain data as an empty archive or fails; refused either way.
bad_archive "$WORK/gzip-only.tgz" "the archive"
mkdir -p "$WORK/nl" && cp "$WORK/src/index.html" "$WORK/nl/" && printf 'x' >"$WORK/nl/a"$'\n'"b"
tar -czf "$WORK/newline.tgz" -C "$WORK/nl" .
bad_archive "$WORK/newline.tgz" "unexpected characters"

test_case "an archive that unpacks to more than 200 MB is refused"
mkdir -p "$WORK/big" && cp "$WORK/src/index.html" "$WORK/big/" && truncate -s 210M "$WORK/big/zeros"
tar -czf "$WORK/big.tgz" -C "$WORK/big" .
rm -rf "$WORK/big"
bad_archive "$WORK/big.tgz" "unpacks to more than"

test_case "when Caddy does not serve the new release, current goes back"
assert_eq v1.1.0 "$(current)" "current before"
touch "$ROOT/caddy-broken"
deploy v1.2.0
assert_eq 1 "$RC" "exit code"$'\n'"$OUT"
assert_contains "$OUT" "does not serve the index.html of v1.2.0"
assert_contains "$OUT" "switching back to v1.1.0"
assert_eq v1.1.0 "$(current)" "current after the failed deploy"
assert_file_missing "$(REL)/v1.2.0"
rm -f "$ROOT/caddy-broken"
deploy v1.2.0
assert_eq 0 "$RC" "the same version deploys once Caddy works"$'\n'"$OUT"

test_case "a failed first deploy leaves no current"
new_root
touch "$ROOT/caddy-broken"
deploy v1.0.0
assert_eq 1 "$RC" "exit code"
assert_contains "$OUT" "removing current"
assert_file_missing "$ROOT/var/www/yomi-tv/current"
assert_file_missing "$(REL)/v1.0.0"
rm -f "$ROOT/caddy-broken"

test_case "the 5 newest releases are kept, plus the one that was live before"
new_root
for v in 1 2 3 4 5 6 7; do
	deploy "v1.0.$v"
	assert_eq 0 "$RC" "deploy v1.0.$v"
	touch -d "@$((1700000000 + v * 60))" "$(REL)/v1.0.$v"
done
assert_eq "v1.0.3 v1.0.4 v1.0.5 v1.0.6 v1.0.7" "$(releases)" "releases after 7 deploys"
admin --switch v1.0.3
assert_eq 0 "$RC" "switch back"$'\n'"$OUT"
touch -d "@1700000000" "$(REL)/v1.0.3"
deploy v1.0.8
assert_eq 0 "$RC" "deploy v1.0.8"
# v1.0.3 is older than the 5 newest but was live until now: kept for a rollback.
assert_eq "v1.0.3 v1.0.4 v1.0.5 v1.0.6 v1.0.7 v1.0.8" "$(releases)" "releases after a rollback and a deploy"

test_case "--list and --switch also handle releases of the old deploy-tv.sh"
new_root
# As the old admin path left them: other names, `current` relative, a lock file.
mkdir -p "$(REL)/20261126T190400Z-5217a6f/assets" "$(REL)/.v9.new"
printf '<!doctype html>old\n' >"$(REL)/20261126T190400Z-5217a6f/index.html"
ln -s releases/20261126T190400Z-5217a6f "$ROOT/var/www/yomi-tv/current"
: >"$ROOT/var/www/yomi-tv/.lock"
admin --list
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "* 20261126T190400Z-5217a6f"
assert_not_contains "$OUT" ".v9.new"
deploy v1.0.0 new
assert_eq 0 "$RC" "deploy after the old releases"$'\n'"$OUT"
assert_contains "$OUT" "previous: 20261126T190400Z-5217a6f"
admin --list
assert_contains "$OUT" "* v1.0.0"
assert_contains "$OUT" "  20261126T190400Z-5217a6f"
admin --switch 20261126T190400Z-5217a6f
assert_eq 0 "$RC" "switch to the old release"$'\n'"$OUT"
assert_eq 20261126T190400Z-5217a6f "$(current)" "current"
admin --switch v9.9.9
assert_eq 2 "$RC" "switch to a missing release"
assert_contains "$OUT" "not installed"
admin --switch ../etc
assert_eq 2 "$RC" "switch to ../etc"
admin --switch .v9.new
assert_eq 2 "$RC" "switch to a temporary directory"
touch "$ROOT/caddy-broken"
admin --switch v1.0.0
assert_eq 1 "$RC" "switch while Caddy is broken"
assert_eq 20261126T190400Z-5217a6f "$(current)" "current after a failed switch"
rm -f "$ROOT/caddy-broken"

test_case "usage"
admin --bogus
assert_eq 2 "$RC" "unknown option"
admin --switch
assert_eq 2 "$RC" "--switch without a version"
admin --list extra
assert_eq 2 "$RC" "--list with an argument"

test_case "a running activation blocks a second one"
new_root
exec 8>"$ROOT/run/yomi-tv-activate.lock"
flock 8
deploy v1.0.0
assert_eq 1 "$RC" "exit code while locked"
assert_contains "$OUT" "another TV app activation is running"
exec 8>&-
deploy v1.0.0
assert_eq 0 "$RC" "after the lock is released"

finish
