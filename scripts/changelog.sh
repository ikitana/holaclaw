#!/usr/bin/env bash
# The changelog and the release notes of the repository it is run in: the
# notes merged with the changes (release-notes/*.md, README.md apart), then
# the list that git-cliff (cliff.toml) writes from the Conventional Commit
# subjects.
#
# Usage:
#   scripts/changelog.sh add v1.2.0     # add the section of v1.2.0 to CHANGELOG.md
#   scripts/changelog.sh notes v1.2.0   # print the notes of the v1.2.0 release
#
# add takes the commits since the last release and the release notes that
# wait in release-notes, and removes those: they are in the section now.
# notes prints the section that add wrote, and fails when CHANGELOG.md has
# none: the release workflow runs it, so nothing is released without its
# changelog. It also fails when a PR or a release note landed after add ran.
# A pre-release (v1.2.0-rc1) has no section: its notes are the release notes
# that wait and the commits since the last release, read from the history.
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

# pending prints the paths of the release notes that wait for a release.
pending() {
  local f
  for f in release-notes/*.md; do
    if [ -f "$f" ] && [ "$f" != release-notes/README.md ]; then
      echo "$f"
    fi
  done
}

# check_pending fails on a release note that would break the section it goes
# into (release-notes/README.md has the format).
check_pending() {
  local f
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    [[ "$(head -n 1 "$f")" == "#### "?* ]] || die "$f does not start with a '#### ' title"
    ! grep -qE '^#{1,3} ' "$f" || die "$f has a heading above '####'"
  done <<< "$(pending)"
}

# with_pending prints the section on stdin with the release notes that wait
# under its heading, in the order of their file names.
with_pending() {
  local files heading f
  files="$(pending)"
  if [ -z "$files" ]; then
    cat
    return
  fi
  IFS= read -r heading
  printf '%s\n\n### Release notes\n' "$heading"
  while IFS= read -r f; do
    printf '\n%s\n' "$(cat "$f")"
  done <<< "$files"
  cat
}

# prs prints the numbers of the PRs linked in the text on stdin.
prs() {
  { grep -oE '/pull/[0-9]+\)' || true; } | tr -dc '0-9\n' | sort -u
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
    check_pending
    new="$(generate "$tag" | with_pending)"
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
    pending | while IFS= read -r f; do rm "$f"; done
    ;;
  notes)
    if [[ "$tag" == *-* ]]; then
      check_pending
      text="$(generate "$tag" | with_pending)"
    else
      [ -f CHANGELOG.md ] || die "no CHANGELOG.md in $PWD"
      text="$(section "$tag" < CHANGELOG.md)"
    fi
    if [[ "$tag" != *-* ]] && [ -n "$text" ]; then
      # An entry can be reworded by hand, so only its PR link is looked for.
      # An entry without one is not checked.
      want="$(generate "$tag")"
      missing="$(comm -23 <(prs <<< "$want") <(prs <<< "$text") | sed 's/^/#/' | xargs)"
      [ -z "$missing" ] ||
        die "the $tag section of CHANGELOG.md lacks $missing: add their entries, or remove the section and run 'just changelog $tag' again"
      # A release note that still waits belongs to this release unless
      # history has moved past its tag.
      if ! git rev-parse -q --verify "refs/tags/$tag" > /dev/null ||
        [ "$(git rev-parse "$tag^{commit}")" = "$(git rev-parse HEAD)" ]; then
        left="$(pending | xargs)"
        [ -z "$left" ] ||
          die "the $tag section of CHANGELOG.md lacks $left: move the text into its release notes and remove the file, or remove the section and run 'just changelog $tag' again"
      fi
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
