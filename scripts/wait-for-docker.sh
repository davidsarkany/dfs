#!/bin/sh
# Waits until the Docker daemon of a CI job answers, and fails if it cannot do what building and
# trying an image needs: only the image store of containerd can hold an image for two
# architectures.
set -eu

for _ in $(seq 60); do
  if store=$(docker info --format '{{.Driver}} {{.DriverStatus}}' 2> /dev/null); then
    echo "Docker stores images with: $store"
    case $store in
    *io.containerd.snapshotter*) exit ;;
    esac
    echo "This is not the image store of containerd, see .github/actions/docker/action.yml." >&2
    exit 1
  fi
  sleep 1
done
echo "The Docker daemon does not answer:" >&2
docker info >&2 || true
exit 1
