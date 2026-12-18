#!/usr/bin/env bash
# Copyright 2026 Terramate GmbH
# SPDX-License-Identifier: MPL-2.0

# bench-compare.sh compares the benchmarks of packages between the commit OLD
# and the working tree, or the commit NEW. It builds one test binary per
# package and side, and runs the binaries in turns, COUNT rounds of one run
# each, so that a drift of the machine affects both sides alike. benchstat
# compares the results.
#
# Settings, from the environment:
#   PKGS       packages to compare (default ./...); only those with benchmarks run
#   OLD        commit to compare against (default: merge base of origin/main and HEAD)
#   NEW        commit to compare (default: the working tree)
#   COUNT      rounds (default 20)
#   BENCH      benchmarks to run, as -test.bench (default .)
#   BENCHTIME  time of each benchmark, as -test.benchtime (default 1s)
#   OUT        directory to keep the raw results old.txt and new.txt in (default: none)

set -o errexit -o nounset -o pipefail

# The last benchstat that builds with the Go of go.mod (1.25).
benchstat=golang.org/x/perf/cmd/benchstat@v0.0.0-20260813145340-fd4a688df892

root=$(git rev-parse --show-toplevel)
# One Go for both sides and benchstat: the one that the repository uses.
go=$(cd "$root" && go env GOROOT)/bin/go
pkgs=${PKGS:-./...}
old=$(git -C "$root" rev-parse --verify "${OLD:-$(git -C "$root" merge-base origin/main HEAD)}^{commit}")
new=${NEW:-}
count=${COUNT:-20}
bench=${BENCH:-.}
benchtime=${BENCHTIME:-1s}

tmp=$(mktemp -d)
worktrees=()
cleanup() {
	# The + form, because Bash 3.2 (macOS) takes an empty array as unset.
	for wt in ${worktrees[@]+"${worktrees[@]}"}; do
		git -C "$root" worktree remove --force "$wt" || true
	done
	rm -rf "$tmp"
}
trap cleanup EXIT

checkout() {
	local dir=$tmp/$1
	git -C "$root" worktree add --quiet --detach "$dir" "$2"
	worktrees+=("$dir")
}

checkout old "$old"
oldsrc=$tmp/old
if [ -n "$new" ]; then
	new=$(git -C "$root" rev-parse --verify "$new^{commit}")
	checkout new "$new"
	newsrc=$tmp/new
	newname=$new
else
	newsrc=$root
	newname="working tree"
fi

# The packages of the new side that have benchmarks, relative to the module.
# A plain assignment, so that a failing go list stops the script.
dirs=$(cd "$newsrc" && "$go" list -f '{{.Dir}}' $pkgs)
rels=()
while read -r dir; do
	if grep -q '^func Benchmark' "$dir"/*_test.go 2>/dev/null; then
		rels+=("${dir#"$newsrc"}")
	fi
done <<<"$dirs"
if [ ${#rels[@]} -eq 0 ]; then
	echo "no benchmarks in $pkgs" >&2
	exit 1
fi

echo "old: $old" >&2
echo "new: $newname" >&2

# One test binary per side and package. A package that the old side does not
# have is only run on the new side; a package that does not build stops the
# script.
mkdir "$tmp/bin"
binary() {
	echo "$tmp/bin/$1$(echo "$2" | tr / _).test"
}
build() {
	local side=$1 src=$2 rel=$3
	[ -d "$src$rel" ] || return 0
	if ! (cd "$src" && "$go" test -c -o "$(binary "$side" "$rel")" ".$rel" >&2); then
		echo "building .$rel of the $side side failed" >&2
		exit 1
	fi
}
oldbins=() newbins=()
for rel in "${rels[@]}"; do
	echo "building .$rel" >&2
	build old "$oldsrc" "$rel"
	build new "$newsrc" "$rel"
	oldbins+=("$(binary old "$rel")")
	newbins+=("$(binary new "$rel")")
done

run() {
	local bin=$1 dir=$2
	[ -e "$bin" ] || return 0
	(cd "$dir" && "$bin" -test.run='^$' -test.bench="$bench" -test.benchtime="$benchtime" \
		-test.benchmem -test.count=1)
}

# Old and new take turns: old first in odd rounds, new first in even ones.
: >"$tmp/old.txt"
: >"$tmp/new.txt"
for round in $(seq 1 "$count"); do
	echo "round $round of $count" >&2
	for i in "${!rels[@]}"; do
		rel=${rels[$i]}
		if [ $((round % 2)) -eq 1 ]; then
			run "${oldbins[$i]}" "$oldsrc$rel" >>"$tmp/old.txt"
			run "${newbins[$i]}" "$newsrc$rel" >>"$tmp/new.txt"
		else
			run "${newbins[$i]}" "$newsrc$rel" >>"$tmp/new.txt"
			run "${oldbins[$i]}" "$oldsrc$rel" >>"$tmp/old.txt"
		fi
	done
done

if [ -n "${OUT:-}" ]; then
	mkdir -p "$OUT"
	cp "$tmp/old.txt" "$tmp/new.txt" "$OUT/"
fi
cd "$tmp" && "$go" run "$benchstat" old.txt new.txt
