#!/usr/bin/env bash
# Tests for deploy/backup.sh: plain and age-encrypted backups, no plaintext
# left behind, retention. Needs root (runuser), sqlite3 and age; skipped
# otherwise (deploy/test/run.sh's container has them).
# shellcheck source=deploy/test/lib.sh
source "$(dirname "$0")/lib.sh"

if [[ $(id -u) != 0 ]] || ! command -v sqlite3 >/dev/null 2>&1 || ! command -v age >/dev/null 2>&1; then
	echo "skipped: needs root, sqlite3 and age"
	exit 0
fi

BACKUP="$DEPLOY_DIR/backup.sh"
WORK=$(mktemp -d)
chmod 0755 "$WORK"
trap 'rm -rf "$WORK"' EXIT

mkdir -p "$WORK/db"
chown nobody "$WORK/db"
runuser -u nobody -- sqlite3 "$WORK/db/a.db" "PRAGMA journal_mode=WAL; CREATE TABLE t(x); INSERT INTO t VALUES ('secret-row');" >/dev/null
DBS="a|$WORK/db/a.db|nobody"$'\n'"missing|$WORK/db/none.db|nobody"
age-keygen -o "$WORK/key" 2>/dev/null
age-keygen -y "$WORK/key" | sed '1i # comment line' >"$WORK/recipients"

# run_backup [recipients file]; sets OUT and RC.
run_backup() {
	RC=0
	OUT=$(BACKUP_DIR="$WORK/backups" BACKUP_KEEP_DAYS=3 YOMI_BACKUP_DATABASES="$DBS" \
		BACKUP_AGE_RECIPIENTS_FILE="${1:-$WORK/none}" bash "$BACKUP" 2>&1) || RC=$?
}
today=$(date +%F)

test_case "unencrypted backup"
run_backup
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "missing: $WORK/db/none.db does not exist yet; skipped"
assert_eq secret-row "$(gunzip -c "$WORK/backups/$today/a.sqlite3.gz" >"$WORK/plain.db" && sqlite3 "$WORK/plain.db" 'select x from t')" "restored row"

test_case "encrypted backup: only .age files, 0600, decryptable"
run_backup "$WORK/recipients"
assert_eq 0 "$RC" "exit code"
assert_contains "$OUT" "compressed, encrypted"
f="$WORK/backups/$today/a.sqlite3.gz.age"
assert_file_exists "$f"
assert_eq 600 "$(stat -c %a "$f")" "mode"
assert_file_missing "$WORK/backups/$today/a.sqlite3.gz"
if grep -aq secret-row "$f"; then fail_test "the encrypted file contains plaintext"; fi
assert_eq secret-row "$(age -d -i "$WORK/key" "$f" | gunzip -c >"$WORK/dec.db" && sqlite3 "$WORK/dec.db" 'select x from t')" "decrypted row"
left=$(find "$WORK/backups" -name '.staging.*' -o -name '*.sqlite3' | grep -v "^$WORK/backups/$today/" || true)
assert_eq "" "$left" "staging leftovers"
assert_eq "" "$(find "$WORK/db" -user root)" "root-owned files next to the database"

test_case "age missing while encryption is configured fails loudly"
mkdir "$WORK/noage"
for b in /usr/bin/* /bin/*; do
	[[ $(basename "$b") == age* ]] || ln -sf "$b" "$WORK/noage/" 2>/dev/null || true
done
RC=0
OUT=$(PATH="$WORK/noage:/usr/sbin:/sbin" BACKUP_DIR="$WORK/backups" YOMI_BACKUP_DATABASES="$DBS" \
	BACKUP_AGE_RECIPIENTS_FILE="$WORK/recipients" bash "$BACKUP" 2>&1) || RC=$?
assert_eq 2 "$RC" "exit code"
assert_contains "$OUT" "age is not installed"

test_case "old backups are removed after BACKUP_KEEP_DAYS"
mkdir -p "$WORK/backups/$(date -d '-3 days' +%F)" "$WORK/backups/$(date -d '-2 days' +%F)"
run_backup "$WORK/recipients"
assert_file_missing "$WORK/backups/$(date -d '-3 days' +%F)"
assert_file_exists "$WORK/backups/$(date -d '-2 days' +%F)"

finish
