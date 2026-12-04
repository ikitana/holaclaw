#!/usr/bin/env bash
# The changelog and the release notes, written by git-cliff (cliff.toml) from
# the Conventional Commit subjects of the repository it is run in.
#
# Usage:
#   scripts/changelog.sh add v1.2.0     # add the section of v1.2.0 to CHANGELOG.md
#   scripts/changelog.sh notes v1.2.0   # print the notes of the v1.2.0 release
#
# add takes the commits since the last release. notes prints the section that
# add wrote, and fails when CHANGELOG.md has none: the release workflow runs
# it, so nothing is released without its changelog. A pre-release
# (v1.2.0-rc1) has no section: its notes are the commits since the last
# release, read from the history.
set -euo pipefail

config="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/cliff.toml"

die() {
  echo "changelog.sh: $*" >&2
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

# generate TAG prints the section git-cliff writes for TAG, as the release
# that HEAD would be. It takes the section from the whole changelog because
# --unreleased and --latest stop at a pre-release tag, ignore_tags or not.
generate() {
  git-cliff --config "$config" --tag "$1" | section "$1"
}

[ "$#" -eq 2 ] || die "usage: changelog.sh add|notes vX.Y.Z"
cmd="$1" tag="$2"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] ||
  die "tag '$tag' is not of the form vX.Y.Z or vX.Y.Z-suffix"

case "$cmd" in
  add)
    [[ "$tag" != *-* ]] || die "$tag is a pre-release: only releases have a section"
    [ -f CHANGELOG.md ] || die "no CHANGELOG.md in $PWD"
    [ -z "$(section "$tag" < CHANGELOG.md)" ] || die "CHANGELOG.md already has $tag"
    new="$(generate "$tag")"
    [ -n "$new" ] || die "git-cliff wrote no section for $tag"
    # The new section goes above the first one, below the header.
    tmp="$(mktemp CHANGELOG.md.XXXXXX)"
    trap 'rm -f "$tmp"' EXIT
    {
      awk '/^## / { exit } { print }' CHANGELOG.md
      printf '%s\n\n' "$new"
      awk '/^## / { found = 1 } found' CHANGELOG.md
    } > "$tmp"
    mv "$tmp" CHANGELOG.md
    ;;
  notes)
    if [[ "$tag" == *-* ]]; then
      text="$(generate "$tag")"
    else
      [ -f CHANGELOG.md ] || die "no CHANGELOG.md in $PWD"
      text="$(section "$tag" < CHANGELOG.md)"
    fi
    # Without the heading: the release is already titled with its tag.
    notes="$(tail -n +2 <<< "$text" | sed '/./,$!d')"
    [ -n "$notes" ] || die "no notes for $tag: add its section with 'just changelog $tag'"
    printf '%s\n' "$notes"
    ;;
  *)
    die "unknown command '$cmd'"
    ;;
esac
