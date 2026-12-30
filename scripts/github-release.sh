#!/bin/sh
# Publishes the release on GitHub for a version whose image has been released. Its text is the part
# of CHANGELOG.md about it. Needs gh, signed in. If it was interrupted, run it again.
#
#   github-release.sh <git tag>
set -eu

tag=$1
here=$(dirname "$0")
version=$(sh "$here/version.sh" of-tag "$tag")
case $version in
*-*) is_trial=true ;;
*) is_trial=false ;;
esac

# Drafts are in the list too. An error must not look like "there is no such release".
releases=$(gh api --paginate 'repos/{owner}/{repo}/releases?per_page=100' \
  --jq '.[] | "\(.tag_name) \(.draft) \(.prerelease)"')
existing=$(printf '%s\n' "$releases" | awk -v tag="$tag" '$1 == tag { print $2, $3 }')
case $existing in
"") ;;
"false $is_trial")
  echo "The release is already there."
  exit
  ;;
*)
  echo "There already is a release for $tag, but it is a draft or of the wrong kind. Delete it, but not the tag, then retry the job release." >&2
  exit 1
  ;;
esac

# Like the name latest of the image: only the highest version that is not a trial. Without being
# told, GitHub takes the newest release.
is_latest=false
if [ "$is_trial" = false ]; then
  published=$(printf '%s\n' "$releases" | awk '$2 $3 == "falsefalse" { sub(/^v/, "", $1); print $1 }')
  highest=$(printf '%s\n' "$published" "$version" | sh "$here/version.sh" highest)
  [ -n "$highest" ] || {
    echo "Cannot find the highest version. Retry the job release." >&2
    exit 1
  }
  [ "$version" != "$highest" ] || is_latest=true
fi

notes=$(mktemp)
trap 'rm -f "$notes"' EXIT
# A trial version may have no part of its own.
awk -v heading="## $version" '$0 == heading { on = 1; next } /^## / { on = 0 } on' "$here/../CHANGELOG.md" > "$notes"
gh release create "$tag" --verify-tag --title "$version" --notes-file "$notes" \
  --prerelease="$is_trial" --latest="$is_latest"
