#!/bin/sh
# Gives an image that has been tried and has passed the acceptance test the name of its version,
# and `latest` if it is the highest one. Does not build or change anything. Needs regctl, signed in
# to the registry.
#
#   release.sh <repository> <git tag> <directory with the trials> <directory with the proofs>
#
# Each directory has a file for each architecture, amd64 and arm64. That of a trial has the digest
# and the version of the image: "sha256:... 1.2.3". That of the acceptance test is what
# acceptance.sh --proof writes: "sha256:... 1.2.3 amd64 10737418240".
#
# Only one may run at a time: the registry itself does not refuse to replace a version. If it was
# interrupted, run it again.
set -eu

repository=$1 tag=$2 trials=$3 proofs=$4
full_size=10737418240 # of the acceptance test, 10 GB
here=$(dirname "$0")
version=$(sh "$here/version.sh" of-tag "$tag")

fail() {
  echo "$*" >&2
  exit 1
}

# Only what was tried counts, not what was built last: somebody may have built again since.
digest=
# check compares the digest and the version in a file with the tag and the files before it.
check() { # <file> <what it is of> <job>
  [ -f "$1" ] || fail "There is no successful $2. Retry the job $3 for it, then release."
  its_digest='' its_version='' its_arch='' its_size=''
  read -r its_digest its_version its_arch its_size < "$1" || true # there may be no line end
  printf '%s\n' "$its_digest" | grep -Eqx 'sha256:[0-9a-f]{64}' ||
    fail "The $2 says \"$its_digest\", which is not a digest. Retry both jobs $3, then release."
  [ "$its_version" = "$version" ] ||
    fail "The $2 was of version \"$its_version\", but the tag is $tag. Re-run all jobs for the tag."
  [ "${digest:-$its_digest}" = "$its_digest" ] ||
    fail "The $2 was of $its_digest, but there is also one of $digest. Retry both jobs try-image, then both jobs acceptance, then release."
  digest=$its_digest
}
for arch in amd64 arm64; do
  check "$trials/$arch" "trial on $arch" try-image
done
for arch in amd64 arm64; do
  check "$proofs/$arch" "acceptance test on $arch" acceptance
  [ "$its_arch" = "$arch" ] ||
    fail "The acceptance test on $arch was of the image for \"$its_arch\". Retry the job acceptance for $arch, then release."
  [ "$its_size" = "$full_size" ] ||
    fail "The acceptance test on $arch was with \"$its_size\" bytes instead of $full_size. Re-run all jobs for the tag."
done

# name_image gives the image one more name in the same repository.
name_image() {
  regctl image copy "$repository@$digest" "$repository:$1" > /dev/null
  named=$(regctl image digest "$repository:$1")
  [ "$named" = "$digest" ] || fail "$1 should be $digest, but is $named."
  echo "$repository:$1 is $digest."
}

# The whole list, and not a question about this one version: an error must not look like "there is
# no such version". The image is in this repository, so there is a list.
names=$(regctl tag ls "$repository")
line_end='
'
case "$line_end$names$line_end" in
*"$line_end$version$line_end"*)
  existing=$(regctl image digest "$repository:$version")
  [ "$existing" = "$digest" ] ||
    fail "$version already exists as $existing. A version is never replaced: release a new one."
  echo "$version already is this image."
  ;;
*) name_image "$version" ;;
esac

case $version in
*-*)
  echo "latest stays as it is: $version is a trial version."
  exit
  ;;
esac
highest=$(printf '%s\n' "$names" "$version" | sh "$here/version.sh" highest)
if [ -z "$highest" ]; then
  fail "Cannot find the highest version, so latest stays as it is. Retry the job release."
elif [ "$version" = "$highest" ]; then
  name_image latest
else
  echo "latest stays as it is: the highest version is $highest, and this is $version."
fi
