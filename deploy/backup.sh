#!/usr/bin/env bash
# Daily backup of the yomi-connect and PowerDNS SQLite databases.
#
# Installed by setup-vps.sh as /usr/local/sbin/yomi-connect-backup and run by
# yomi-connect-backup.timer. Uses `sqlite3 .backup` (consistent while the
# services run), checks each copy with `PRAGMA integrity_check`, compresses
# it into $BACKUP_DIR/<YYYY-MM-DD>/ and removes days older than
# $BACKUP_KEEP_DAYS. Each database is read as the user that owns it, so
# SQLite never leaves root-owned -wal/-shm files behind.
#
# When $BACKUP_AGE_RECIPIENTS_FILE (one age public key per line, written by
# setup-vps.sh from BACKUP_AGE_RECIPIENTS) exists, each compressed copy is
# encrypted with age (<name>.sqlite3.gz.age) and no plaintext copy is kept.
#
# These backups live on the same disk: copy $BACKUP_DIR off the VPS
# regularly (see docs/operations.md, "Backups").
set -euo pipefail

BACKUP_DIR="${BACKUP_DIR:-/var/backups/yomi-connect}"
BACKUP_KEEP_DAYS="${BACKUP_KEEP_DAYS:-14}"
BACKUP_AGE_RECIPIENTS_FILE="${BACKUP_AGE_RECIPIENTS_FILE:-/etc/yomi-connect/backup-recipients}"

# name|database path|owner (YOMI_BACKUP_DATABASES: newline-separated, tests only)
DATABASES=(
	"yomi-connect|/var/lib/yomi-connect/yomi-connect.db|yomi-connect"
	"pdns|/var/lib/powerdns/pdns.sqlite3|pdns"
)
if [[ -n ${YOMI_BACKUP_DATABASES:-} ]]; then
	mapfile -t DATABASES <<<"$YOMI_BACKUP_DATABASES"
fi

[[ $BACKUP_DIR == /* ]] || { echo "BACKUP_DIR must be an absolute path" >&2; exit 2; }
if [[ ! $BACKUP_KEEP_DAYS =~ ^[0-9]+$ ]] || ((BACKUP_KEEP_DAYS < 1)); then
	echo "BACKUP_KEEP_DAYS must be a positive number" >&2
	exit 2
fi

encrypt=0
if [[ -f $BACKUP_AGE_RECIPIENTS_FILE ]] && grep -q '^age1' "$BACKUP_AGE_RECIPIENTS_FILE"; then
	command -v age >/dev/null 2>&1 || { echo "$BACKUP_AGE_RECIPIENTS_FILE is set up but age is not installed (apt install age)" >&2; exit 2; }
	encrypt=1
fi

umask 077
# 0711: the database owners must reach their staging directory, but only
# root can list the backups. The dated directories themselves are 0700.
install -d -m 0711 "$BACKUP_DIR"
chmod 0711 "$BACKUP_DIR"
today=$(date +%F)
dest="$BACKUP_DIR/$today"
staging=$(mktemp -d "$BACKUP_DIR/.staging.XXXXXX")
trap 'rm -rf -- "$staging"' EXIT
chmod 0711 "$staging"

rc=0
for entry in "${DATABASES[@]}"; do
	IFS='|' read -r name db owner <<<"$entry"
	if [[ ! -f $db ]]; then
		echo "$name: $db does not exist yet; skipped"
		continue
	fi
	# SQLite needs to create a journal next to the copy, so give the owner
	# its own directory inside the root-only staging directory.
	install -d -m 0700 -o "$owner" "$staging/$name"
	out="$staging/$name/$name.sqlite3"
	if ! runuser -u "$owner" -- sqlite3 "$db" ".backup '$out'"; then
		echo "$name: sqlite3 .backup failed" >&2
		rc=1
		continue
	fi
	# Checked and compressed as the owner too: root never opens files in the
	# owner-writable directory (which could be swapped for symlinks). The
	# compressed copy is written by root into the root-only staging directory.
	check=$(runuser -u "$owner" -- sqlite3 "$out" 'PRAGMA integrity_check;' 2>&1 || true)
	if [[ $check != ok ]]; then
		echo "$name: integrity check of the backup failed: $check" >&2
		rc=1
		continue
	fi
	if ((encrypt)); then
		result="$staging/$name.sqlite3.gz.age"
		runuser -u "$owner" -- gzip -9 -c "$out" | age -e -R "$BACKUP_AGE_RECIPIENTS_FILE" -o "$result" || {
			echo "$name: compressing or encrypting the backup failed" >&2
			rm -f "$result"
			rm -rf -- "${staging:?}/$name"
			rc=1
			continue
		}
	else
		result="$staging/$name.sqlite3.gz"
		runuser -u "$owner" -- gzip -9 -c "$out" >"$result" || {
			echo "$name: compressing the backup failed" >&2
			rm -f "$result"
			rm -rf -- "${staging:?}/$name"
			rc=1
			continue
		}
	fi
	# The uncompressed copy is plaintext: remove it right away.
	rm -rf -- "${staging:?}/$name"
	chmod 0600 "$result"
	echo "$name: backed up $(stat -c %s "$result") bytes ($( ((encrypt)) && echo "compressed, encrypted" || echo compressed))"
done

results=$(find "$staging" -mindepth 1 -maxdepth 1 -type f -name '*.sqlite3.gz*')
if [[ -n $results ]]; then
	install -d -m 0700 "$dest"
	# Names are fixed (<name>.sqlite3.gz[.age]); no whitespace.
	# shellcheck disable=SC2086
	mv -f $results "$dest"/
	# A re-run on the day encryption was switched on leaves no plaintext
	# copy of today behind.
	if ((encrypt)); then rm -f -- "$dest"/*.sqlite3.gz; fi
	echo "backups written to $dest"
fi

# Retention: remove dated directories older than BACKUP_KEEP_DAYS days.
cutoff=$(date -d "-$BACKUP_KEEP_DAYS days" +%F)
for dir in "$BACKUP_DIR"/[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]; do
	[[ -d $dir ]] || continue
	day=$(basename "$dir")
	if [[ $day < $cutoff || $day == "$cutoff" ]]; then
		echo "removing old backup $day"
		rm -rf -- "$dir"
	fi
done

exit "$rc"
