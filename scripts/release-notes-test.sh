#!/usr/bin/env bash
# Tests scripts/release-notes.sh, scripts/subjects.sh and cliff.toml against
# a throwaway repository of synthetic commits. `just release-notes-test` runs
# it.
set -euo pipefail

script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/release-notes.sh"
subjects="$(dirname "$script")/subjects.sh"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"

export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.com
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.com
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null

failed=0
fail() {
  echo "FAIL: $*" >&2
  failed=1
}

# has TEXT WANT and lacks TEXT UNWANTED compare whole lines.
has() { grep -qxF -- "$2" <<< "$1" || fail "missing line '$2' in:"$'\n'"$1"; }
lacks() { ! grep -qF -- "$2" <<< "$1" || fail "unexpected '$2' in:"$'\n'"$1"; }

# refuses WANT ARGS... runs the script, which must fail and say WANT.
refuses() {
  local want="$1" out
  shift
  if out="$("$script" "$@" 2>&1)"; then
    fail "release-notes.sh $* succeeded"
  elif [[ "$out" != *"$want"* ]]; then
    fail "release-notes.sh $* said '$out', not '$want'"
  fi
}

# bad_subject WANT ARGS... runs subjects.sh, which must fail and say WANT.
bad_subject() {
  local want="$1" out
  shift
  if out="$("$subjects" "$@" 2>&1)"; then
    fail "subjects.sh $* succeeded"
  elif [[ "$out" != *"$want"* ]]; then
    fail "subjects.sh $* said '$out', not '$want'"
  fi
}

commit() { git commit -q --allow-empty -m "$1"; }

# note NAME TITLE BODY stages a release note, for the next commit.
note() {
  mkdir -p release-notes
  printf '#### %s\n\n%s\n' "$2" "$3" > "release-notes/$1.md"
  git add "release-notes/$1.md"
}

# notes TAG prints the notes of TAG.
notes() { "$script" "$1" 2> /dev/null; }

# asset TAG WANT checks the RELEASE_NOTES.md of TAG.
asset() {
  local out
  out="$("$script" --notes-only "$1")" || fail "release-notes.sh --notes-only $1 failed"
  [ "$out" = "$2" ] || fail "the RELEASE_NOTES.md of $1 is:"$'\n'"$out"
}

git init -q -b main
commit "feat: add the first thing"
git tag v1.0.0
# README.md is not a release note; it is committed further down.
mkdir release-notes
echo "# Release notes" > release-notes/README.md
note gadget "Gadgets" "Try gadget add."
commit "feat(api): add a widget (#2)"
commit "chore: tidy up (#3)"
commit "fix(cli): mend the widget (#4)"
# A pre-release is not a boundary: v1.1.0 starts at v1.0.0.
git tag v1.1.0-rc1
note old-widget "The old widget is gone" "Use POST /v1/new instead."
commit "feat(api)!: drop the old widget (#5)

BREAKING CHANGE: POST /v1/old is gone.
Use POST /v1/new instead."
commit "ci!: need a new runner (#6)"
commit "not a conventional commit"

link() { echo "([#$1](https://github.com/ikitana/holaclaw/pull/$1))"; }

# The release notes added since the last release come first, in the order of
# their file names, then the list, breaking changes at its top.
want="### Release notes

#### Gadgets

Try gadget add.

#### The old widget is gone

Use POST /v1/new instead.

### Breaking changes"
# check TAG checks the notes of TAG, a release or a pre-release of v1.1.0.
check() {
  local out
  out="$(notes "$1")"
  [[ "$out" == "$want"* ]] || fail "the notes of $1 do not start with its release notes:"$'\n'"$out"
  has "$out" "- **api:** drop the old widget $(link 5)"
  lacks "$out" "POST /v1/old is gone."
  has "$out" "- need a new runner $(link 6)"
  has "$out" "### Features"
  has "$out" "- **api:** add a widget $(link 2)"
  has "$out" "### Fixes"
  has "$out" "- **cli:** mend the widget $(link 4)"
  has "$out" "**Full changelog**: <https://github.com/ikitana/holaclaw/compare/v1.0.0...$1>"
  lacks "$out" "tidy up"
  lacks "$out" "not a conventional commit"
  lacks "$out" "add the first thing"
  lacks "$out" "## v1"
  [ "$(grep -cF "drop the old widget" <<< "$out")" = 1 ] || fail "a breaking change is listed twice in:"$'\n'"$out"
}
check v1.1.0-rc2
check v1.1.0
# RELEASE_NOTES.md has the release notes alone, without their heading.
notes_v1_1="#### Gadgets

Try gadget add.

#### The old widget is gone

Use POST /v1/new instead."
asset v1.1.0-rc2 "$notes_v1_1"
asset v1.1.0 "$notes_v1_1"
# The same once the tag exists, as when the release starts from a pushed tag.
git tag v1.1.0-rc2
check v1.1.0-rc2
git tag -d v1.1.0-rc2 > /dev/null

# Only what is committed is released.
printf '#### Gizmos\n\nTry gizmo add.\n' > release-notes/gizmo.md
check v1.1.0
rm release-notes/gizmo.md

# A release note that would break the notes is refused. One that is removed
# before the release is not in it.
mkdir -p release-notes
echo "The widget is gone." > release-notes/untitled.md
git add release-notes/untitled.md
commit "chore: add a note without a title"
refuses "release-notes/untitled.md does not start with" v1.1.0
refuses "release-notes/untitled.md does not start with" v1.1.0-rc2
refuses "release-notes/untitled.md does not start with" --notes-only v1.1.0
git rm -q release-notes/untitled.md
note heading "Title" "## Too high"
commit "chore: add a note with a heading"
refuses "release-notes/heading.md has a heading above" v1.1.0
git rm -q release-notes/heading.md
commit "chore: remove the note"
check v1.1.0

refuses "not of the form" 1.1.0
refuses "not of the form" "v1.1"
refuses "usage"
refuses "usage" notes v1.1.0
refuses "usage" --notes-only

# Tagging the release changes nothing, and neither does what is merged after
# it: that belongs to the next release, with only its own release notes.
git tag v1.1.0
check v1.1.0
note gizmo "Gizmos" "Try gizmo add."
commit "feat: add a gizmo (#10)"
check v1.1.0
next="### Release notes

#### Gizmos

Try gizmo add.

### Features

- add a gizmo $(link 10)

**Full changelog**: <https://github.com/ikitana/holaclaw/compare/v1.1.0...v1.2.0>"
[ "$(notes v1.2.0)" = "$next" ] || fail "the notes of v1.2.0 are:"$'\n'"$(notes v1.2.0)"
# A release note of an older release that is edited or removed stays out of
# this one, and in its own release as it was.
echo "Or gadget new." >> release-notes/gadget.md
git rm -q release-notes/old-widget.md
git add release-notes/gadget.md
commit "chore: tidy the release notes"
[ "$(notes v1.2.0)" = "$next" ] || fail "an older release note changed the notes of v1.2.0:"$'\n'"$(notes v1.2.0)"
check v1.1.0
asset v1.1.0 "$notes_v1_1"
asset v1.2.0 $'#### Gizmos\n\nTry gizmo add.'

# The first release has every release note there is, here none.
first="$(notes v1.0.0)"
has "$first" "- add the first thing"
lacks "$first" "widget"
lacks "$first" "### Release notes"
# A release with no release notes has only the list.
git tag v1.2.0
commit "fix: mend the gizmo (#11)"
has "$(notes v1.3.0)" "- mend the gizmo $(link 11)"
lacks "$(notes v1.3.0)" "### Release notes"
asset v1.3.0 ""
# A release with nothing listed is still released, with the link alone.
git tag v1.3.0
commit "chore: tidy up once more (#12)"
[ "$(notes v1.4.0)" = "**Full changelog**: <https://github.com/ikitana/holaclaw/compare/v1.3.0...v1.4.0>" ] ||
  fail "the notes of v1.4.0 are:"$'\n'"$(notes v1.4.0)"

# subjects.sh: the commits of a range, then the title of the PR.
"$subjects" v1.0.0..v1.1.0-rc1 || fail "subjects.sh refused conventional commits"
"$subjects" v1.0.0..v1.1.0-rc1 "feat(api): add a widget" || fail "subjects.sh refused a conventional title"
bad_subject "is not a Conventional Commit subject: not a conventional commit" v1.0.0..HEAD
bad_subject "the PR title is not a Conventional Commit subject: Fix the widget" v1.0.0..v1.1.0-rc1 "Fix the widget"
bad_subject "the PR title" v1.0.0..v1.1.0-rc1 "fix: Mend the widget"
bad_subject "the PR title" v1.0.0..v1.1.0-rc1 "fix: mend the widget."
bad_subject "the PR title" v1.0.0..v1.1.0-rc1 "fix:mend the widget"
bad_subject "the PR title" v1.0.0..v1.1.0-rc1 "feature: add a widget"
bad_subject "the PR title" v1.0.0..v1.1.0-rc1 "fix: $(printf 'x%.0s' {1..73})"
bad_subject "usage" v1.0.0

# A breaking change adds a release note: README.md is not one.
git switch -q -c breaking main
commit "fix(api)!: rename the gizmo"
bad_subject "is a breaking change, and the branch adds no release note" main..breaking
bad_subject "the PR title is a breaking change" v1.3.0..main "feat!: drop the gadget"
git add release-notes/README.md
git commit -q -m "docs: explain the release notes"
bad_subject "is a breaking change, and the branch adds no release note" main..breaking
printf '#### The gizmo is renamed\n\nUse gizmo2.\n' > release-notes/gizmo-rename.md
git add release-notes/gizmo-rename.md
git commit -q -m "docs: note the gizmo's new name"
"$subjects" main..breaking || fail "subjects.sh refused a breaking change with its release note"
"$subjects" main..breaking "fix(api)!: rename the gizmo" || fail "subjects.sh refused a breaking title with its release note"
git switch -q main
git switch -q -c side v1.0.0
commit "fix: mend a side thing"
git merge -q --no-ff -m "Merge branch 'main' into side" main
bad_subject "is not a Conventional Commit subject: Merge branch" v1.1.0..HEAD
bad_subject "usage"
bad_subject "usage" a b c

if [ "$failed" -ne 0 ]; then
  exit 1
fi
echo "release-notes-test: ok"
