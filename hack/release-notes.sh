#!/usr/bin/env bash

# Copyright 2026 Terramate GmbH
# SPDX-License-Identifier: MPL-2.0

# Prints the section of CHANGELOG.md that describes a version, as the notes of
# its release. A release candidate is described by the section "Unreleased".
#
# Usage: release-notes.sh <version> [<changelog>]

set -euo pipefail

version="${1:?usage: release-notes.sh <version> [<changelog>]}"
version="${version#v}"
changelog="${2:-CHANGELOG.md}"

section="$version"
if [[ "$version" == *-* ]]; then
    section="Unreleased"
fi

# GitHub shows each line break of release notes, so wrapped lines are joined.
# Headings and the lines of quotes, tables and HTML are kept as they are.
notes="$(awk -v heading="## $section" '
    function flush() { if (have) print line; have = 0 }

    { sub(/\r$/, "") }
    !code && /^## / { found = ($0 == heading); next }
    !found { next }
    /^[ \t]*```/ { flush(); print; code = !code; next }
    code { print; next }
    /^[ \t]*$/ { flush(); print ""; next }
    /^[ \t]*[>|<]/ { flush(); print; next }
    /^#/ { flush(); print; next }
    /^[ \t]*([-*+]|[0-9]+\.)[ \t]/ { flush(); line = $0; have = 1; next }
    have { sub(/^[ \t]+/, ""); line = line " " $0; next }
    { line = $0; have = 1 }
    END { flush() }
' "$changelog" | sed '/./,$!d')"

if [[ -z "$notes" ]]; then
    echo "error: $changelog has no section \"## $section\" with notes for version $version" >&2
    exit 1
fi

printf '%s\n' "$notes"
