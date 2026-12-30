#!/bin/sh
# Says random bytes in hexadecimal, for names and passwords. Fails if there are none: without
# this check, all names would be the same.
#
#   random.sh <number of bytes>
set -eu

text=$(od -An -N "$1" -tx1 /dev/urandom | tr -d ' \n') # hides an error of od
if [ "${#text}" != $(($1 * 2)) ] || [ -n "$(printf %s "$text" | tr -d 0-9a-f)" ]; then
  echo "Cannot make $1 random bytes." >&2
  exit 1
fi
echo "$text"
