#!/bin/sh
# The acceptance test: uploads and downloads 10 GB through Nginx, with broken connections and
# killed servers on the way, and measures the memory of the server. The pipeline of each release
# runs it, see "Acceptance test" in CONTRIBUTING.md. Needs Docker with Compose, and removes everything
# it has made.
#
#   acceptance.sh [--size <size>] [--seed <seed>] [--image <image>] [--proof <file>]
#
#   --size   How much, like 200MB, which is the least. 10GB if it is missing. Units are powers of
#            1024, as in the settings of DFS.
#   --seed   Repeats the content and the interruptions of an earlier run. A number.
#   --image  The image to test. If it is missing, one is built from this source.
#   --proof  A new file for release.sh, written only if the test passes: the digest, the version
#            and the architecture of the image that has run, and the size in bytes.
set -eu

fail() {
  echo "$*" >&2
  exit 1
}
usage() {
  sed -n '/^#   acceptance.sh/,/^set/s/^# \{0,1\}//p' "$0" >&2
  exit 2
}

size=10GB seed='' SERVER_IMAGE='' proof=''
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] && [ -n "$2" ] || usage
  case $1 in
  --size) size=$2 ;;
  --seed) seed=$2 ;;
  --image) SERVER_IMAGE=$2 ;;
  --proof) proof=$2 ;;
  *) usage ;;
  esac
  shift 2
done
case $size in
*MB) unit=1048576 number=${size%MB} ;;
*GB) unit=1073741824 number=${size%GB} ;;
*) usage ;;
esac
case $number in
'' | 0* | *[!0-9]* | ???????*) usage ;;
esac
SIZE=$((number * unit))
[ "$SIZE" -ge $((200 * 1048576)) ] || fail "$size is too little for all interruptions. Take at least 200MB."
SEED=${seed:-$(od -An -N 4 -tu4 /dev/urandom | tr -d ' \n')}
case $SEED in
'' | *[!0-9]*) fail "The seed must be a number, not \"$SEED\"." ;;
esac

[ -z "$proof" ] || [ ! -e "$proof" ] || fail "$proof already exists."

here=$(dirname "$0")
# Not the process ID: in a container, that is always the same.
project=dfs-acceptance-$(sh "$here/random.sh" 6)
image=${SERVER_IMAGE:-$project-server}
SERVER_IMAGE=$image
CLIENT_IMAGE=$project-client
PASSWORD=$(sh "$here/random.sh" 16)
export SERVER_IMAGE CLIENT_IMAGE PASSWORD SIZE SEED
export COMPOSE_PROFILES='' # only those that are chosen below, whatever the caller has
# Git Bash on Windows would make Windows paths of these.
export MSYS2_ARG_CONV_EXCL='/dfs;/etc'
run='' # or exec, to become the program instead of starting it
compose() { $run docker compose --progress quiet -p "$project" -f "$here/../docs/compose.yaml" -f "$here/../acceptance/compose.yaml" "$@"; }

# The sample has a volume with a fixed name, which can be a real one on this machine. The test
# deletes its volumes, so do not even start if something does not belong to it.
config=$(compose --profile client config)
names=$(printf '%s\n' "$config" | sed -n 's/^ *name: *//p')
case "$names" in
*"$project-data"*) ;;
*) fail "The test cannot find its own volume, $project-data, in what Compose would do. Nothing was started." ;;
esac
for name in $names; do
  case $name in
  "$project" | "$project"[-_]*) ;;
  *) fail "The test would use \"$name\", which is not its own. Nothing was started." ;;
  esac
done

client='' result='' began=$(date +%s)
finish() {
  status=$?
  trap - EXIT
  trap '' HUP INT TERM # clean up in any case
  if [ -n "$client" ]; then # it was interrupted
    kill "$client" 2> /dev/null || true
    wait "$client" || true
  fi
  if [ "$result" = failed ]; then
    echo "The end of the logs:" >&2
    compose logs --tail 30 dfs nginx >&2 || true
  fi
  is_clean=yes
  compose --profile client down --volumes --remove-orphans --timeout 1 || is_clean=no
  for made in "$project-server" "$project-client"; do
    if ! found=$(docker image ls --quiet "$made"); then
      is_clean=no
    elif [ -n "$found" ]; then
      docker image rm "$made" > /dev/null || is_clean=no
    fi
  done
  if [ "$is_clean" = no ]; then
    echo "Not everything could be removed. The names of what is left begin with $project." >&2
    status=1
  fi
  if [ "$status" = 0 ] && [ -n "$proof" ]; then
    echo "$digest $version $arch $SIZE" > "$proof" || status=1
  fi
  if [ "$status" = 0 ]; then
    echo "The acceptance test has PASSED, in $(($(date +%s) - began)) seconds."
  else
    echo "The acceptance test has FAILED." >&2
  fi
  exit "$status"
}
trap finish EXIT
trap 'exit 1' HUP INT TERM

echo "Seed: $SEED"
echo "Size: $size, $SIZE bytes"

# 1 GB more, for the images, the database and what DFS keeps free.
needed=$((SIZE / 1024 + 1048576))
expect_space() { # <where> <output of df -Pk>
  free=$(printf '%s\n' "$2" | awk 'NR == 2 { print $4 }')
  case $free in
  '' | *[!0-9]*) fail "Cannot find out how much space is free $1." ;;
  esac
  [ "$free" -ge "$needed" ] ||
    fail "There is not enough space $1: $((free / 1024)) MB are free, and $((needed / 1024)) MB are needed."
}
space=$(compose run --rm --no-deps -T --entrypoint df nginx -Pk /etc/nginx/certs)
expect_space "where Docker keeps volumes" "$space"
# Docker Desktop keeps them in a file that grows. What is free in there may not exist outside.
disk=${LOCALAPPDATA:-}/Docker/wsl/disk/docker_data.vhdx
if [ -n "${LOCALAPPDATA:-}" ] && [ -e "$disk" ]; then
  space=$(df -Pk "$disk")
  expect_space "on the disk of Docker Desktop" "$space"
fi

if [ "$image" = "$project-server" ]; then
  docker build --quiet --tag "$image" "$here/.." > /dev/null
fi
docker build --quiet --tag "$CLIENT_IMAGE" "$here/../acceptance" > /dev/null

compose run --rm -T certificate
result=failed # until the end
compose up --detach --wait --wait-timeout 90 nginx dfs # until it is healthy
container=$(compose ps --quiet dfs)
version=$(compose exec -T dfs /dfs version)
digest=$(docker inspect -f '{{.Image}}' "$container")
echo "Image: $image, version $version, $digest"
if [ -n "$proof" ]; then
  # Other image stores do not know this, and have another digest than the registry.
  arch=$(docker inspect -f '{{.ImageManifestDescriptor.Platform.Architecture}}' "$container") ||
    fail "--proof needs the image store of containerd in Docker."
fi
echo "$PASSWORD" | compose exec -T dfs /dfs create-admin acceptance

# In the background, because the shell only notices Ctrl+C while it is waiting.
{
  run='exec' # so that $! is the program itself
  compose run --rm -T client
} &
client=$!
if wait "$client"; then client=''; else
  client=''
  exit 1
fi

# The client has killed 4 processes. If there were more starts, one has ended by itself.
restarts=$(docker inspect -f '{{.RestartCount}}' "$container")
[ "$restarts" = 4 ] || fail "Docker has started the server again $restarts times instead of 4."
result=''
