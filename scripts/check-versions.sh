#!/bin/sh
# Checks that all files name the same version of what several of them need. Otherwise, an update of
# only one of them could release a program that was built with another Go than the tested one.
set -eu
export LC_ALL=C
cd "$(dirname "$0")/.."
ci=.github/workflows/ci.yml

status=0
same() { # <what> <pattern of what is before the version> <file>...
  what=$1 before=$2 first=''
  shift 2
  for file in "$@"; do
    versions=$(sed -nE "s#.*$before([^ \"]+).*#\\2#p" "$file" | sed -E 's/^v//; s/-(bookworm|noble)$//' | sort -u)
    first=${first:-$versions}
    if [ -z "$versions" ] || [ "$versions" != "$first" ]; then
      echo "$file should have $what $first, but has: ${versions:-none}" >&2
      status=1
    fi
  done
  echo "$what $first"
}

same Go '(^go |golang:)' go.mod Dockerfile acceptance/Dockerfile browser/Dockerfile "$ci" \
  .github/workflows/vulnerabilities.yml CONTRIBUTING.md
same Playwright '(playwright:|"@playwright/test": ")' browser/package.json browser/Dockerfile "$ci"
same regctl '(regclient/regctl:)' "$ci" .github/workflows/release.yml CONTRIBUTING.md
exit "$status"
