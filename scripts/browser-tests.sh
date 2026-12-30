#!/bin/sh
# Runs the tests of the web interface in Chromium, Firefox and WebKit, against the program built
# from this source. Needs only Docker, works on Linux and in Git Bash, and removes the container and
# the image it has made. See "Browser tests" in CONTRIBUTING.md.
#
#   browser-tests.sh [<options and files for "playwright test">]
#
#   browser-tests.sh                                  all tests in all browsers
#   browser-tests.sh --project=firefox                in one browser
#   browser-tests.sh tests/files.spec.js              one file
#   browser-tests.sh -g "asks first"                  the tests with this in their name
#
# After a failure, browser/test-results has pictures, traces and the logs of the servers.
set -eu

cd "$(dirname "$0")/.."
results=browser/test-results
# Not the process ID: in a container, that is always the same.
name=dfs-browser-$(sh scripts/random.sh 6)

container() { docker container ls --all --quiet --filter "name=^$name\$"; }

client=''
finish() {
  status=$?
  trap - EXIT
  trap '' HUP INT TERM # clean up in any case
  is_clean=yes
  # Docker may still be making the container.
  while [ -n "$client" ] && kill -0 "$client" 2> /dev/null && left=$(container) && [ -z "$left" ]; do sleep 1; done
  left=$(container) || is_clean=no
  if [ -n "$left" ]; then
    docker stop --time 5 "$name" > /dev/null || is_clean=no
    if [ "$status" != 0 ] && MSYS2_ARG_CONV_EXCL="*" docker cp --quiet "$name:/browser/test-results" browser/ 2> /dev/null; then
      echo "What the failures looked like is in $results." >&2
    fi
    docker rm --force --volumes "$name" > /dev/null || is_clean=no
  fi
  left=$(docker image ls --quiet "$name") || is_clean=no
  if [ -n "$left" ]; then
    docker image rm "$name" > /dev/null || is_clean=no
  fi
  [ -z "$client" ] || wait "$client" 2> /dev/null || true
  if [ "$is_clean" = no ]; then
    echo "Not everything could be removed. The name of what is left is $name." >&2
    status=1
  fi
  exit "$status"
}
trap finish EXIT
trap 'exit 1' HUP INT TERM

rm -rf "$results" # of an earlier run
echo "Building the program and the tests. The first time, this downloads the browsers, about 1 GB."
docker build --quiet --tag "$name" --file browser/Dockerfile . > /dev/null

# In the background, because the shell only notices Ctrl+C while it is waiting. Without the variable,
# Git Bash would make Windows paths of some arguments.
MSYS2_ARG_CONV_EXCL='*' docker run --init --name "$name" "$name" "$@" &
client=$!
wait "$client"
