#!/usr/bin/env bash
# Refuse a libsurrealdb_embedded_rs build that does not embed the expected
# SurrealDB major. The Makefile reuses libraries cached under build/, so a
# library built from the 3.x wrapper can otherwise end up in a 4.x package.
#
# Usage: scripts/check-surrealdb-lib.sh MAJOR PATH...
#   PATH is a library file or a directory searched for libsurrealdb_embedded_rs.*
# The version is read from the crate source paths the Rust build leaves in the
# library (".../surrealdb-4.0.1/src/..."). Exit 1 on a mismatch or when no
# library is found.
set -euo pipefail

expected="${1:?usage: check-surrealdb-lib.sh MAJOR PATH...}"
shift
[ "$#" -gt 0 ] || { echo "check-surrealdb-lib: no path given" >&2; exit 2; }

libs=()
for p in "$@"; do
    if [ -d "$p" ]; then
        while IFS= read -r f; do libs+=("$f"); done < <(find "$p" -name 'libsurrealdb_embedded_rs.*' -type f \( -name '*.so' -o -name '*.dylib' -o -name '*.dll' \))
    elif [ -f "$p" ]; then
        libs+=("$p")
    fi
done
if [ "${#libs[@]}" -eq 0 ]; then
    echo "check-surrealdb-lib: no libsurrealdb_embedded_rs found in: $*" >&2
    exit 1
fi

status=0
for lib in "${libs[@]}"; do
    versions=$(LC_ALL=C grep -aoE '/surrealdb-[0-9]+\.[0-9]+\.[0-9]+/src/' "$lib" | sed -E 's#/surrealdb-([0-9.]+)/src/#\1#' | sort -u | tr '\n' ' ')
    versions="${versions% }"
    if [ -z "$versions" ]; then
        echo "check-surrealdb-lib: cannot read the SurrealDB version of $lib" >&2
        status=1
        continue
    fi
    for v in $versions; do
        if [ "${v%%.*}" != "$expected" ]; then
            echo "check-surrealdb-lib: $lib embeds SurrealDB $v, expected major $expected." >&2
            echo "  Rebuild it from the 4.x wrapper (SURREALDB_EMBEDDED_DIR=/www/MCP/Remembrances/surrealdb-embedded-v4)" >&2
            echo "  and remove the cached copies under build/ (libs, embedded-libs, variants)." >&2
            status=1
            continue 2
        fi
    done
    echo "check-surrealdb-lib: $lib embeds SurrealDB $versions"
done
exit "$status"
