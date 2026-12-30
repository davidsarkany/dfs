#!/bin/sh
# What is a version, and which one is the highest.
#
#   version.sh of-tag <git tag>   says the version of a Git tag: 1.2.3 for v1.2.3. Fails if the tag
#                                 is not v and a version as in SemVer, or has build metadata
#                                 ("+..."), which the name of an image cannot have.
#   version.sh highest            reads names from standard input, one per line, and says the
#                                 highest version. Ignores trial versions like 1.2.3-rc.1 and
#                                 everything that is not a version.
set -eu
export LC_ALL=C

number='(0|[1-9][0-9]*)'
released="$number\.$number\.$number"
part='(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)'
trial="$released-$part(\.$part)*"

case "${1-} $#" in
"of-tag 2")
  version=${2#v}
  if [ "v$version" != "$2" ] || [ "${#version}" -gt 128 ] ||
    ! printf '%s\n' "$version" | grep -Eqx "$released|$trial"; then
    echo "$2 is not a version tag like v1.2.3 or v1.2.3-rc.1." >&2
    exit 1
  fi
  echo "$version"
  ;;
"highest 1")
  # Not one pipe, because that hides errors. For grep, 1 only means that there is none.
  versions=$(grep -Ex "$released") || [ $? = 1 ]
  [ -n "$versions" ] || exit 0
  versions=$(printf '%s\n' "$versions" | sort -t . -k 1,1n -k 2,2n -k 3,3n)
  printf '%s\n' "$versions" | sed -n '$p'
  ;;
*)
  sed -n '2,/^set/s/^# \{0,1\}//p' "$0" >&2
  exit 2
  ;;
esac
