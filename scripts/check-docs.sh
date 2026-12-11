#!/usr/bin/env bash
# Refuses server addresses and admin user names in the tracked documents (*.md) of this public
# repository: the docs name the machines by host name and the user as <admin>.
#
#     scripts/check-docs.sh        (from the repository root; CI runs it on every push)
#
# Everywhere: a public IPv4 or global IPv6 address (loopback, private, link-local, CGNAT and the
# documentation ranges 192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24 and 2001:db8::/32 are fine).
# Where deploy/*.env exist (your Mac, not CI): also their ADMIN_USER and their *IP* values.
set -euo pipefail

docs=$(git ls-files -- '*.md')
[[ -n $docs ]] || exit 0

# The values from the local env files, one per line: user names as "u:<name>", addresses as "a:<ip>".
secrets=""
for env in deploy/*.env; do
	[[ -f $env ]] || continue
	secrets+=$(awk -F= '
		/^[[:space:]]*#/ || NF < 2 { next }
		{
			key = $1; sub(/^[[:space:]]*(export[[:space:]]+)?/, "", key)
			val = substr($0, index($0, "=") + 1); gsub(/["'\'']/, "", val)
			if (key == "ADMIN_USER") kind = "u"; else if (key ~ /IP/) kind = "a"; else next
			n = split(val, parts, /[ ,]+/)
			for (i = 1; i <= n; i++) { v = parts[i]; sub(/\/[0-9]+$/, "", v); if (v != "") print kind ":" v }
		}' "$env")$'\n'
done

status=0
while IFS= read -r doc; do
	[[ -f $doc ]] || continue
	# The values go in through the environment: awk -v takes no newline, and its error would print them.
	SECRETS=$secrets awk -v file="$doc" '
		function octets_public(ip,    o) {
			split(ip, o, ".")
			if (o[1] > 255 || o[2] > 255 || o[3] > 255 || o[4] > 255) return 0
			if (o[1] == 0 || o[1] == 10 || o[1] == 127 || o[1] >= 224) return 0
			if (o[1] == 169 && o[2] == 254) return 0
			if (o[1] == 172 && o[2] >= 16 && o[2] <= 31) return 0
			if (o[1] == 192 && o[2] == 168) return 0
			if (o[1] == 100 && o[2] >= 64 && o[2] <= 127) return 0
			if (o[1] == 192 && o[2] == 0 && o[3] == 2) return 0
			if (o[1] == 198 && o[2] == 51 && o[3] == 100) return 0
			if (o[1] == 203 && o[2] == 0 && o[3] == 113) return 0
			return 1
		}
		function word_in(s, w,    i, before, after) {
			while ((i = index(s, w)) > 0) {
				before = i == 1 ? "" : substr(s, i - 1, 1)
				after = substr(s, i + length(w), 1)
				if (before !~ /[A-Za-z0-9_.-]/ && after !~ /[A-Za-z0-9_-]/) return 1
				s = substr(s, i + length(w))
			}
			return 0
		}
		BEGIN { n = split(ENVIRON["SECRETS"], list, "\n") }
		{
			line = $0; bad = ""
			rest = line
			while (match(rest, /[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+/)) {
				ip = substr(rest, RSTART, RLENGTH)
				pre = RSTART > 1 ? substr(rest, RSTART - 1, 1) : ""
				post = substr(rest, RSTART + RLENGTH, 1)
				if (pre !~ /[0-9.]/ && post != "." && octets_public(ip)) bad = "a public IPv4 address"
				rest = substr(rest, RSTART + RLENGTH)
			}
			rest = tolower(line)
			while (match(rest, /[23][0-9a-f][0-9a-f][0-9a-f]:[0-9a-f:]*:[0-9a-f:]*/)) {
				ip = substr(rest, RSTART, RLENGTH)
				pre = RSTART > 1 ? substr(rest, RSTART - 1, 1) : ""
				if (pre !~ /[0-9a-f:]/ && ip !~ /^2001:0?db8:/) bad = "a global IPv6 address"
				rest = substr(rest, RSTART + RLENGTH)
			}
			for (i = 1; i <= n; i++) {
				if (list[i] == "") continue
				kind = substr(list[i], 1, 1); v = substr(list[i], 3)
				if (word_in(line, v)) bad = kind == "u" ? "the admin user from deploy/*.env" : "an address from deploy/*.env"
			}
			if (bad != "") { printf "%s:%d: %s (name the machine by host name, the user as <admin>)\n", file, NR, bad; found = 1 }
		}
		END { exit found }' "$doc" || status=1
done <<<"$docs"
exit "$status"
