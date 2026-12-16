#!/usr/bin/env bash
# Checks what a PR adds to the next release (DEVELOPMENT.md, "Releasing").
#
# What it lands on main is a Conventional Commit subject (AGENTS.md):
# git-cliff leaves any other subject out of the release notes without a word. A
# squash merge lands the PR's title, or the subject of its only commit; a
# rebase merge lands every commit.
#
# A breaking change (`!` in a subject) adds a release note, which says what
# to do about it (release-notes/README.md).
#
# Usage:
#   scripts/subjects.sh origin/main..HEAD              # the commits of a branch
#   scripts/subjects.sh origin/main..HEAD "fix: ..."   # and the title of its PR
set -euo pipefail

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ] || [[ "$1" != ?*..?* ]]; then
  echo "subjects.sh: usage: subjects.sh BASE..HEAD [TITLE]" >&2
  exit 1
fi
base="${1%%..*}" head="${1##*..}"

# The type, the optional scope, an optional `!`, then a description of at
# most 72 characters that starts with neither a capital nor a space and ends
# with neither a period nor a space. A merge commit fails it: rebase the
# branch instead.
subject='^(feat|fix|docs|refactor|perf|test|build|ci|chore)(\([a-z0-9/_-]+\))?(!?): [^A-Z ].{0,70}[^. ]$'

failed=0 breaking=""
check() {
  if [[ ! "$2" =~ $subject ]]; then
    echo "subjects.sh: $1 is not a Conventional Commit subject: $2" >&2
    failed=1
  elif [ -n "${BASH_REMATCH[3]}" ]; then
    breaking="$1"
  fi
}

commits="$(git log --format='%h %s' "$base..$head")"
while read -r hash text; do
  [ -z "$hash" ] || check "commit $hash" "$text"
done <<< "$commits"
[ "$#" -lt 2 ] || check "the PR title" "$2"

if [ -n "$breaking" ]; then
  added="$(git diff --name-only --diff-filter=A "$base...$head" -- 'release-notes/*.md' ':!release-notes/README.md')"
  if [ -z "$added" ]; then
    echo "subjects.sh: $breaking is a breaking change, and the branch adds no release note for it (release-notes/README.md)" >&2
    failed=1
  fi
fi

exit "$failed"
