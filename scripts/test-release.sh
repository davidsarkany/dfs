#!/bin/sh
# Tests version.sh and release.sh against a registry that is empty and will be thrown away, and
# github-release.sh without GitHub. Needs regctl. See "Run the tests" in CONTRIBUTING.md.
#
#   test-release.sh <host:port of the registry>
set -eu

registry=$1
here=$(dirname "$0")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export REGCTL_CONFIG="$work/regctl.json"
regctl registry set --tls disabled "$registry"

fail() {
  echo "FAILED: $*" >&2
  exit 1
}

# put_image makes a small image for amd64 and arm64 under a temporary name, and says its digest.
put_image() {
  for arch in amd64 arm64; do
    printf '{"architecture":"%s","os":"linux","config":{"Labels":{"test":"%s"}},"rootfs":{"type":"layers","diff_ids":[]}}' \
      "$arch" "$2" > "$work/config"
    config=$(regctl blob put "$1" < "$work/config")
    printf '{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"%s","size":%s},"layers":[]}' \
      "$config" "$(wc -c < "$work/config")" | regctl manifest put "$1:$arch" > /dev/null
  done
  regctl index create "$1:candidate-$2" --ref "$1:amd64" --ref "$1:arm64"
  regctl tag rm "$1:amd64"
  regctl tag rm "$1:arm64"
  regctl image digest "$1:candidate-$2"
}

# release <repository> <digest> <git tag>: both trials and both acceptance tests were of this image
# and this version.
release() {
  try_all "$2" "${3#v}"
  release_tried "$1" "$3"
}
try_all() { # <digest> <version>
  mkdir -p "$work/trials" "$work/proofs"
  # Not "arch": the callers have a loop with that, and there are no local variables.
  for each in amd64 arm64; do
    echo "$1 $2" > "$work/trials/$each"
    echo "$1 $2 $each 10737418240" > "$work/proofs/$each"
  done
}
release_tried() { sh "$here/release.sh" "$1" "$2" "$work/trials" "$work/proofs" > "$work/log" 2>&1; }

expect_log() { grep -Fq -e "$1" "$work/log" || fail "another error: $(cat "$work/log")"; }

# broken <program> <commands> puts a program that does this before the real one.
broken() {
  rm -rf "${work:?}/bin"
  mkdir "$work/bin"
  printf '#!/bin/sh\n%s\n' "$2" > "$work/bin/$1"
  chmod +x "$work/bin/$1"
}
with_broken() { (PATH="$work/bin:$PATH" && "$@"); }

expect() { # <repository> <name> <digest>
  actual=$(regctl image digest "$1:$2") || fail "$2 is missing"
  [ "$actual" = "$3" ] || fail "$2 is $actual, not $3"
}

expect_missing() { # <repository> <name>
  names=$(regctl tag ls "$1")
  ! printf '%s\n' "$names" | grep -Fqx -e "$2" || fail "there is $2"
}

echo "== Tags"
for tag in v0.0.0 v1.0.0 v1.10.0 v1.0.0-rc.1 v1.0.0-0 v1.0.0-0a.x-y.10 v1.0.0--; do
  [ "$(sh "$here/version.sh" of-tag "$tag")" = "${tag#v}" ] || fail "$tag was refused"
done
long=$(printf '%0128d' 0 | tr 0 a)
for tag in "" v 1.0.0 vv1.0.0 v1 v1.0 v1.0.0.0 v01.0.0 v1.00.0 v1.0.01 v1.0.0- v1.0.0-rc..1 v1.0.0-rc.01 \
  v1.0.0+build v1.0.0-rc.1+build v1.0.0-rc_1 "v1.0.0 " "v1.0.0-é" V1.0.0 vlatest "v1.0.0-$long"; do
  ! sh "$here/version.sh" of-tag "$tag" > /dev/null 2>&1 || fail "\"$tag\" was accepted"
done

echo "== Order"
highest() { printf '%s\n' "$@" | sh "$here/version.sh" highest; }
[ "$(highest 1.9.0 1.10.0 1.2.0)" = 1.10.0 ] || fail "1.10.0 > 1.9.0"
[ "$(highest 9.0.0 10.0.0 1.99.99)" = 10.0.0 ] || fail "10.0.0 > 9.0.0"
[ "$(highest 1.0.2 1.0.10 1.0.9)" = 1.0.10 ] || fail "1.0.10 > 1.0.9"
[ "$(highest 1.0.0 2.0.0-rc.1 latest candidate-9.0.0 v8.0.0 7.0)" = 1.0.0 ] || fail "not released"
none=$(highest 2.0.0-rc.1 latest) || fail "no released version is not an error"
[ -z "$none" ] || fail "there is no released version"
for program in grep sort; do
  broken "$program" 'exit 2'
  ! with_broken highest 1.0.0 > /dev/null 2>&1 || fail "an error of $program was not noticed"
done

echo "== Releases"
r=$registry/dfs
old=$(put_image "$r" old)
new=$(put_image "$r" new)
[ "$old" != "$new" ] || fail "the two images are the same"

release "$r" "$old" v1.0.0-rc.1 || fail "trial version: $(cat "$work/log")"
expect "$r" 1.0.0-rc.1 "$old"
expect_missing "$r" latest

release "$r" "$old" v1.0.0 || fail "first release: $(cat "$work/log")"
expect "$r" 1.0.0 "$old"
expect "$r" latest "$old"
[ "$(regctl manifest get "$r:1.0.0" --format '{{range .Manifests}}{{.Platform}} {{end}}')" = "linux/amd64 linux/arm64 " ] ||
  fail "1.0.0 does not have both architectures"

release "$r" "$new" v1.9.0 || fail "second release: $(cat "$work/log")"
expect "$r" latest "$new"
release "$r" "$old" v1.10.0 || fail "1.10.0: $(cat "$work/log")"
expect "$r" latest "$old"
release "$r" "$new" v1.9.1 || fail "a lower version: $(cat "$work/log")"
expect "$r" 1.9.1 "$new"
expect "$r" latest "$old"
release "$r" "$new" v2.0.0-rc.1 || fail "a higher trial version: $(cat "$work/log")"
expect "$r" latest "$old"

echo "== What exists is not replaced"
for tag in v1.10.0 v1.0.0-rc.1; do
  ! release "$r" "$new" "$tag" || fail "$tag was replaced"
  expect_log "already exists"
  expect "$r" "${tag#v}" "$old"
done
expect "$r" latest "$old"

echo "== A retry finishes the work"
regctl tag rm "$r:latest"
release "$r" "$old" v1.10.0 || fail "a retry: $(cat "$work/log")"
expect "$r" latest "$old"
release "$r" "$old" v1.0.0 || fail "a retry after higher releases: $(cat "$work/log")"
expect "$r" latest "$old"
# If the highest version cannot be found, latest must not silently stay behind.
regctl tag rm "$r:latest"
for commands in 'exit 2' 'exit 0'; do
  broken sort "$commands"
  ! with_broken release "$r" "$old" v1.10.0 || fail "it did not notice that sort does not work: $commands"
  expect_missing "$r" latest
done
release "$r" "$old" v1.10.0 || fail "a retry after an error of sort: $(cat "$work/log")"
expect "$r" latest "$old"

echo "== The temporary name can go"
regctl tag rm "$r:candidate-old"
expect_missing "$r" candidate-old
expect "$r" 1.10.0 "$old"

echo "== Refused"
before=$(regctl tag ls "$r")
! release "$r" "$new" 3.0.0 || fail "a tag without v"
! release "$r" "$new" v3.0.0+build || fail "build metadata"
! release "$r" "" v3.0.0 || fail "no digest"
# refused <file> <its content, or - for no file> <error>: everything else is as it should be.
refused() {
  try_all "$new" 3.0.0
  if [ "$2" = - ]; then mv "$work/$1" "$work/missing"; else echo "$2" > "$work/$1"; fi
  ! release_tried "$r" v3.0.0 || fail "released with \"$2\" in $1"
  expect_log "$3"
}
full=10737418240
for arch in amd64 arm64; do
  refused "trials/$arch" - "no successful trial on $arch. Retry the job try-image"
  refused "trials/$arch" "" "which is not a digest. Retry both jobs try-image"
  refused "trials/$arch" "$old 3.0.0" "Retry both jobs try-image, then both jobs acceptance"
  refused "trials/$arch" "$new 3.0.1" "The trial on $arch was of version \"3.0.1\""

  proof=proofs/$arch
  refused "$proof" - "no successful acceptance test on $arch. Retry the job acceptance"
  refused "$proof" "" "which is not a digest. Retry both jobs acceptance"
  refused "$proof" "$old 3.0.0 $arch $full" "Retry both jobs try-image, then both jobs acceptance"
  refused "$proof" "$new 3.0.1 $arch $full" "The acceptance test on $arch was of version \"3.0.1\""
  refused "$proof" "$new 3.0.0 riscv64 $full" "was of the image for \"riscv64\". Retry the job acceptance for $arch"
  refused "$proof" "$new 3.0.0 $arch 209715200" "with \"209715200\" bytes instead of $full"
  refused "$proof" "$new 3.0.0" "was of the image for \"\"" # a trial is no acceptance test
done
# Both acceptance tests agree, but not with the trials.
try_all "$old" 3.0.0
for arch in amd64 arm64; do echo "$new 3.0.0" > "$work/trials/$arch"; done
! release_tried "$r" v3.0.0 || fail "the acceptance tests were of another image than the trials"
expect_log "The acceptance test on amd64 was of $old"
! release "$r" "sha256:$(printf %064d 0)" v3.0.0 || fail "an image that does not exist"
[ "$(regctl tag ls "$r")" = "$before" ] || fail "something was released"
! release localhost:1/dfs "$new" v3.0.0 || fail "no registry"
! grep -q " is $new" "$work/log" || fail "it did not notice that there is no registry"

# If only the list fails, nobody can say whether the version exists.
broken regctl "[ \"\$1 \$2\" != 'tag ls' ] || exit 1
exec '$(command -v regctl)' \"\$@\""
! with_broken release "$r" "$new" v3.0.0 || fail "released without the list"
[ "$(regctl tag ls "$r")" = "$before" ] || fail "something was released without the list"

echo "== Releases on GitHub"
# github <list of releases> <git tag>: gh says this list, and only writes down what it should create.
github() {
  printf '%s\n' "$1" > "$work/releases"
  rm -f "$work/created"
  broken gh "case \"\$1 \$2\" in
'api --paginate') cat '$work/releases' ;;
'release create') echo \"\$*\" > '$work/created' ;;
*) exit 1 ;;
esac"
  with_broken sh "$here/github-release.sh" "$2" > "$work/log" 2>&1
}
expect_created() { # <git tag> <options>
  grep -q "^release create $1 --verify-tag --title ${1#v} .* $2\$" "$work/created" || fail "$1: $(cat "$work/created")"
}
github "" v1.0.0 || fail "first release on GitHub: $(cat "$work/log")"
expect_created v1.0.0 "--prerelease=false --latest=true"
github "v1.0.0 false false" v1.1.0-rc.1 || fail "trial version on GitHub: $(cat "$work/log")"
expect_created v1.1.0-rc.1 "--prerelease=true --latest=false"
others="v1.10.0 false false
v2.0.0-rc.1 false true
v3.0.0 true false
v4.0.0 false true
v1.9.0 false false"
github "$others" v1.9.1 || fail "a lower version on GitHub: $(cat "$work/log")"
expect_created v1.9.1 "--prerelease=false --latest=false"
github "$others" v1.11.0 || fail "a higher version on GitHub: $(cat "$work/log")"
expect_created v1.11.0 "--prerelease=false --latest=true"
for tag in v1.10.0 v2.0.0-rc.1; do
  github "$others" "$tag" || fail "a retry on GitHub: $(cat "$work/log")"
  [ ! -e "$work/created" ] || fail "$tag was created again"
done
for existing in "v3.0.0 true false" "v3.0.0 false true"; do
  ! github "$existing" v3.0.0 || fail "it did not notice a draft or a wrong kind: $existing"
  expect_log "Delete it"
  [ ! -e "$work/created" ] || fail "created besides $existing"
done
broken gh '[ "$1" != api ]'
! with_broken sh "$here/github-release.sh" v1.0.0 > /dev/null 2>&1 || fail "an error of gh was not noticed"

echo "All tests have passed."
