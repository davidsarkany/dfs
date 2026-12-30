#!/bin/sh
# Tries an image like somebody who installs it: starts it with docs/compose.yaml, creates the first
# User, uploads a small file and downloads it again. Needs Docker with Compose, and removes
# everything it has started.
#
#   try-image.sh <image> <expected version> <expected architecture, like amd64>
set -eu

image=$1 version=$2 arch=$3
curl_image=curlimages/curl:8.24.0
here=$(dirname "$0")
# Not the process ID: in a container, that is always the same.
project=dfs-trial-$(sh "$here/random.sh" 6)
password=$(sh "$here/random.sh" 16)
work=$(mktemp -d)
# Git Bash on Windows would make a Windows path of /dfs.
export MSYS2_ARG_CONV_EXCL=/dfs

cat > "$work/trial.yaml" <<END
services:
  dfs:
    image: $image
    restart: "no"
    ports: !reset []
    environment:
      DFS_BASE_URL: http://localhost:8080
      DFS_MIN_FREE_SPACE: 100MB
volumes:
  data:
    name: $project-data
END
compose() { docker compose --progress quiet -p "$project" -f "$here/../docs/compose.yaml" -f "$work/trial.yaml" "$@"; }

# The sample has a volume with a fixed name, which can be a real one on this machine. The trial
# deletes its volumes, so do not even start if something does not belong to it.
config=$(compose config)
names=$(printf '%s\n' "$config" | sed -n 's/^ *name: *//p')
line_end='
'
case "$line_end$names$line_end" in
*"$line_end$project-data$line_end"*) ;;
*)
  echo "The trial cannot find its own volume, $project-data, in what Compose would do. Nothing was started." >&2
  rm -rf "$work"
  exit 1
  ;;
esac
for name in $names; do
  case $name in
  "$project" | "$project"[-_]*) ;;
  *)
    echo "The trial would use \"$name\", which is not its own. Nothing was started." >&2
    rm -rf "$work"
    exit 1
    ;;
  esac
done

finish() {
  status=$?
  trap - EXIT
  if [ "$status" != 0 ]; then
    echo "The trial has FAILED. The log of the server:" >&2
    compose logs dfs >&2 || true
  fi
  compose down --volumes --timeout 10 || status=1
  rm -rf "$work"
  exit "$status"
}
trap finish EXIT
trap 'exit 1' HUP INT TERM

expect() { # <what> <actual> <expected>
  if [ "$2" != "$3" ]; then
    echo "$1: \"$2\" instead of \"$3\"" >&2
    exit 1
  fi
  echo "$1: $2"
}

compose up --detach --wait --wait-timeout 90 # until it is healthy
# Each output goes into a variable first, so that a command that fails ends the trial.
container=$(compose ps --quiet dfs)
actual=$(docker inspect -f '{{.ImageManifestDescriptor.Platform.Architecture}}' "$container")
expect "Architecture" "$actual" "$arch"
actual=$(compose exec -T dfs /dfs version)
expect "dfs version" "$actual" "$version"
log=$(compose logs --no-log-prefix dfs)
case $log in
*'msg="server started" version='"$version "*) echo "The log says the version too." ;;
*)
  echo "The log does not say that version $version has started." >&2
  exit 1
  ;;
esac

echo "$password" | compose exec -T dfs /dfs create-admin trial

# The image has no shell and no curl. This container shares the network and the processes with it.
PASSWORD=$password docker run --rm --interactive --env PASSWORD --network "container:$container" \
  --pid "container:$container" --entrypoint sh "$curl_image" -euo pipefail <<'END'
cd /tmp
uid=$(sed -n 's/^Uid:[[:space:]]*\([0-9]*\).*/\1/p' /proc/1/status)
[ "$uid" = 65532 ] || { echo "The server runs as user \"$uid\"." >&2; exit 1; }
echo "The server runs as user $uid."

api=http://localhost:8080/api/v1
# value reads one text from a JSON object.
value() { sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p"; }
send() { curl -sS --fail-with-body --max-time 60 "$@"; }

echo "{\"username\":\"trial\",\"password\":\"$PASSWORD\"}" |
  send -c cookies -H "Content-Type: application/json" -d @- "$api/session"
user=$(send -b cookies "$api/session" | sed -n 's/.*"user":{"id":\([0-9]*\).*/\1/p')
key=$(send -b cookies -H "Content-Type: application/json" -d '{"name":"trial"}' "$api/keys?user=$user" | value key)
echo "Authorization: Bearer ${key:?There is no API Key.}" > header

head -c 1000000 /dev/urandom > sent
link=$(send -T sent -H @header "$api/upload/trial.bin" | value direct_link)
send -o received "${link:?There is no link.}"
cmp sent received
echo "A file was uploaded and downloaded again."
END
echo "The trial of $image has succeeded."
