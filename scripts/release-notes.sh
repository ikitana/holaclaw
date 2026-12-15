#!/usr/bin/env bash
# The notes of a release of the repository it is run in, as the release
# workflow publishes them: the release notes merged with its changes
# (release-notes/*.md, README.md apart), then the list that git-cliff
# (cliff.toml) writes from the Conventional Commit subjects.
#
# Usage:
#   scripts/release-notes.sh v1.2.0                # print the notes of the v1.2.0 release
#   scripts/release-notes.sh --notes-only v1.2.0   # only its release notes, without the
#                                                  # list: the RELEASE_NOTES.md of the
#                                                  # release, or nothing when it has none
#
# Everything is read from the history, so nothing is prepared or committed
# for a release. The release is the commit of its tag, or HEAD until it is
# tagged, and its changes are the commits since the release before it. A
# release note belongs to the first release whose commit has its file and
# whose predecessor does not: the files stay in the repository, and one that
# is edited or removed later changes no other release. A pre-release
# (v1.2.0-rc1) is not a boundary: its notes and commits come again in the
# release it leads to.
set -euo pipefail

config="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/cliff.toml"

die() {
  echo "release-notes.sh: $*" >&2
  exit 1
}

# section TAG prints TAG's section of the changelog on stdin, heading
# included, without the blank lines after it.
section() {
  awk -v heading="## $1 " '
    index($0, heading) == 1 { found = 1 }
    found && /^## / && index($0, heading) != 1 { exit }
    found { text = text $0 "\n" }
    END { sub(/\n+$/, "", text); if (text != "") print text }
  '
}

# generate TAG prints the section git-cliff writes for TAG: the release it
# tags, or the one that HEAD would be when no release has the tag yet. It
# takes the section from the whole changelog because --unreleased and
# --latest stop at a pre-release tag, ignore_tags or not.
generate() {
  if [[ "$1" != *-* ]] && git rev-parse -q --verify "refs/tags/$1" > /dev/null; then
    git-cliff --config "$config" | section "$1"
  else
    git-cliff --config "$config" --tag "$1" | section "$1"
  fi
}

# last_release COMMIT prints the tag of the last release at or before COMMIT,
# or the empty tree when there is none.
last_release() {
  git describe --tags --abbrev=0 --match 'v[0-9]*' --exclude '*-*' "$1" 2> /dev/null ||
    git hash-object -t tree /dev/null
}

notes_only=false
if [ "${1:-}" = --notes-only ]; then
  notes_only=true
  shift
fi
[ "$#" -eq 1 ] || die "usage: release-notes.sh [--notes-only] vX.Y.Z"
tag="$1"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] ||
  die "tag '$tag' is not of the form vX.Y.Z or vX.Y.Z-suffix"

if git rev-parse -q --verify "refs/tags/$tag" > /dev/null; then
  ref="$tag" since="$(last_release "$tag^")"
else
  ref=HEAD since="$(last_release HEAD)"
fi

# The release notes added since the last release, in the order of their file
# names. One that would break the notes is refused (release-notes/README.md
# has the format).
notes=""
while IFS= read -r f; do
  [ -n "$f" ] || continue
  text="$(git show "$ref:$f")"
  [[ "$(head -n 1 <<< "$text")" == "#### "?* ]] || die "$f does not start with a '#### ' title"
  ! grep -qE '^#{1,3} ' <<< "$text" || die "$f has a heading above '####'"
  notes+=$'\n'"$text"$'\n'
done <<< "$(git diff --name-only --diff-filter=A -M "$since" "$ref" -- 'release-notes/*.md' ':!release-notes/README.md' | LC_ALL=C sort)"

if "$notes_only"; then
  printf '%s' "${notes#$'\n'}"
  exit
fi

# Without the heading: the release is already titled with its tag.
list="$(generate "$tag" | tail -n +2 | sed '/./,$!d')"
# git-cliff writes no section for a release without a commit it lists: the
# link it ends a section with is then all there is to say.
if [ -z "$list" ] && git rev-parse -q --verify "refs/tags/$since" > /dev/null; then
  list="**Full changelog**: <https://github.com/ikitana/holaclaw/compare/$since...$tag>"
fi
[ -n "$notes$list" ] || die "no notes for $tag"
if [ -n "$notes" ]; then
  printf '### Release notes\n%s\n' "$notes"
fi
printf '%s\n' "$list"
