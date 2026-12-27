#!/bin/sh
# Shows which stored products are read differently than on another branch: their
# category, size, condition and so on. For changes to words in config/ or to the
# patterns in extract.go, such as a new language.
#   ./compare.sh [branch, origin/main by default] [all: dropped products too]
set -eu
cd "$(dirname "$0")"
base=${1:-origin/main}
tmp=$(mktemp -d)
trap 'git worktree remove --force "$tmp/base" 2>/dev/null || true; rm -rf "$tmp"' EXIT
git worktree add -q --detach "$tmp/base" "$base"
cp readings_test.go "$tmp/base/"
export READINGS_DATA="$PWD/data"
READINGS="$tmp/new" go test -count=1 -run '^TestReadings$' . >"$tmp/log" 2>&1 || { cat "$tmp/log"; exit 1; }
(cd "$tmp/base" && READINGS="$tmp/old" go test -count=1 -run '^TestReadings$' . >"$tmp/log" 2>&1) || { cat "$tmp/log"; exit 1; }
paste "$tmp/old" "$tmp/new" | awk -F'\t' -v all="${2:-}" '
	$1 $2 $3 != $5 $6 $7 { print "the two lists differ in length or order"; exit 1 }
	$4 != $8 && (all == "all" || $1 == "followed") {
		split($4, a, ": "); n[a[1] ~ /^(size|condition) of/ ? substr(a[1], 1, index(a[1], " ") - 1) : a[1]]++
		print $1, $2, $3; print "    " $4 "  ->  " $8
	}
	END { print ""; for (k in n) { print n[k], "changed:", k; any = 1 } if (!any) print "no product is read differently" }'
