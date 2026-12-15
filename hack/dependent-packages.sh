#!/bin/bash
# Copyright 2026 Terramate GmbH
# SPDX-License-Identifier: MPL-2.0

# Prints the Go packages whose tests must run because a package they depend on
# changed, but which Terramate does not select as changed on its own.
#
# Terramate selects a Go package (stack) only when a file in its own directory
# changed. It does not know Go imports. This script follows them: it prints the
# directory of every package with the "golang" tag whose test binary depends,
# directly or transitively, on a package whose code changed between the given
# git base ref and HEAD. Packages Terramate already selects as changed are left
# out, so that the output adds to `terramate script run --changed`.
#
# The package code changed when a non-test .go file in its directory, or a file
# it embeds, changed. A file counts as embedded when it is under the fixed part
# of an embed pattern (the part before the first *, ? or [), so that a deleted
# file of an embedded directory counts too. A change in go.mod or go.sum
# affects every package.
#
# Usage: hack/dependent-packages.sh <git-base-ref>
#
# Set TERRAMATE to choose the terramate binary (default: terramate).

set -euo pipefail

base=${1:?usage: $0 <git-base-ref>}
terramate=${TERRAMATE:-terramate}

rootdir=$(go list -m -f '{{.Dir}}')
cd "$rootdir"
module=$(go list -m)

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Same files that `terramate --changed --git-change-base` sees: git diff-tree
# lists a moved file at its old and its new path.
git diff --name-only --no-renames "$base" HEAD >"$tmp/changed-files"

"$terramate" list --tags golang >"$tmp/stacks"
"$terramate" list --tags golang --changed --git-change-base "$base" >"$tmp/changed-stacks"

# Embed patterns of each package, as the fixed path before the first glob
# character: "<import path> <path prefix relative to the root>".
# go list fails on a package that does not load, instead of leaving it out.
go list -f '{{$p := .}}{{range .EmbedPatterns}}{{$p.ImportPath}} {{$p.Dir}}/{{.}}{{"\n"}}{{end}}' ./... |
    awk -v root="$rootdir/" '
        NF {
            path = substr($2, length(root) + 1)
            sub(/\/all:/, "/", path)
            if (match(path, /[*?[]/)) path = substr(path, 1, RSTART - 1)
            print $1, path
        }
    ' >"$tmp/embeds"

# Every package, with its tests, and what it depends on:
# "<package dir relative to the root>|<import path>|<dep>,<dep>,...".
# -test adds the test variants, whose deps include what the tests import.
go list -test -f '{{.Dir}}|{{.ImportPath}}|{{join .Deps ","}}' ./... |
    awk -v root="$rootdir" -F'|' '
        $1 == "" { next }
        { dir = ($1 == root) ? "." : substr($1, length(root) + 2); print dir "|" $2 "|" $3 }
    ' >"$tmp/deps"

awk -v module="$module" '
    FILENAME == ARGV[1] {
        # changed files
        if ($0 == "go.mod" || $0 == "go.sum") all = 1
        if ($0 ~ /\.go$/ && $0 !~ /_test\.go$/) {
            dir = $0
            if (sub("/[^/]*$", "", dir)) changed[module "/" dir] = 1
            else changed[module] = 1
        }
        changedfile[$0] = 1
        next
    }
    FILENAME == ARGV[2] {
        # embeds: import path, path prefix
        for (file in changedfile) if (index(file, $2) == 1) changed[$1] = 1
        next
    }
    FILENAME == ARGV[3] { stack[$0] = 1; next }
    FILENAME == ARGV[4] { tested[$0] = 1; next }
    {
        # deps: dir|import path|deps
        split($0, f, "|")
        dir = f[1]
        if (!(dir in stack) || (dir in tested) || (dir in affected)) next
        n = split(f[2] "," f[3], deps, ",")
        for (i = 1; i <= n; i++) {
            dep = deps[i]
            sub(/ \[.*\]$/, "", dep)
            if (all || (dep in changed)) { affected[dir] = 1; break }
        }
    }
    END { for (dir in affected) print (dir == "." ? "." : "./" dir) }
' "$tmp/changed-files" "$tmp/embeds" "$tmp/stacks" "$tmp/changed-stacks" "$tmp/deps" | sort
