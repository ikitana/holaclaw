#!/usr/bin/env bash
# Tests scripts/changelog.sh, scripts/subjects.sh and cliff.toml against a
# throwaway repository of synthetic commits. `just changelog-test` runs it.
set -euo pipefail

script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/changelog.sh"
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
    fail "changelog.sh $* succeeded"
  elif [[ "$out" != *"$want"* ]]; then
    fail "changelog.sh $* said '$out', not '$want'"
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

git init -q -b main
commit "feat: add the first thing"
git tag v1.0.0
# The changelog as it was at v1.0.0, written to CHANGELOG.md further down.
first="$(git-cliff --config "$(dirname "$script")/../cliff.toml" 2> /dev/null)"
commit "feat(api): add a widget (#2)"
commit "chore: tidy up (#3)"
commit "fix(cli): mend the widget (#4)"
# A pre-release is not a boundary: v1.1.0 starts at v1.0.0.
git tag v1.1.0-rc1
commit "feat(api)!: drop the old widget (#5)

BREAKING CHANGE: POST /v1/old is gone.
Use POST /v1/new instead."
commit "ci!: need a new runner (#6)"
commit "not a conventional commit"

link() { echo "([#$1](https://github.com/ikitana/holaclaw/pull/$1))"; }

# A pre-release needs no CHANGELOG.md: its notes come from the history.
notes="$("$script" notes v1.1.0-rc2 2> /dev/null)"
has "$notes" "- **api:** add a widget $(link 2)"
has "$notes" "- **cli:** mend the widget $(link 4)"
has "$notes" "- **api:** drop the old widget $(link 5)"
has "$notes" "**Full changelog**: <https://github.com/ikitana/holaclaw/compare/v1.0.0...v1.1.0-rc2>"
lacks "$notes" "## v1"
# The same once the tag exists, as when the release starts from a pushed tag.
git tag v1.1.0-rc2
[ "$("$script" notes v1.1.0-rc2 2> /dev/null)" = "$notes" ] || fail "the notes of v1.1.0-rc2 change once it is tagged"
git tag -d v1.1.0-rc2 > /dev/null

refuses "no CHANGELOG.md" notes v1.1.0
refuses "no CHANGELOG.md" add v1.1.0

# Release notes wait in release-notes, README.md apart. A pre-release prints
# them above the list, in the order of their file names.
mkdir release-notes
echo "# Release notes" > release-notes/README.md
printf '#### The old widget is gone\n\nUse POST /v1/new instead.\n\n' > release-notes/old-widget.md
printf '#### Gadgets\n\nTry gadget add.\n' > release-notes/gadget.md
notes="$("$script" notes v1.1.0-rc2 2> /dev/null)"
want="### Release notes

#### Gadgets

Try gadget add.

#### The old widget is gone

Use POST /v1/new instead.

### Breaking changes"
[[ "$notes" == "$want"* ]] || fail "the notes of v1.1.0-rc2 do not start with its release notes:"$'\n'"$notes"
has "$notes" "- **cli:** mend the widget $(link 4)"

# A release note that would break the section is refused.
echo "The widget is gone." > release-notes/untitled.md
refuses "release-notes/untitled.md does not start with" notes v1.1.0-rc2
rm release-notes/untitled.md
printf '#### Title\n\n## Too high\n' > release-notes/heading.md
refuses "release-notes/heading.md has a heading above" notes v1.1.0-rc2

printf '%s\n' "$first" > CHANGELOG.md
before="$(cat CHANGELOG.md)"

refuses "no notes for v1.1.0" notes v1.1.0
refuses "already has v1.0.0" add v1.0.0
refuses "pre-release" add v1.1.0-rc2
refuses "not of the form" add 1.1.0
refuses "not of the form" notes "v1.1"
refuses "unknown command" remove v1.1.0
refuses "usage" notes
refuses "release-notes/heading.md has a heading above" add v1.1.0
[ "$(cat CHANGELOG.md)" = "$before" ] || fail "a refused command changed CHANGELOG.md"
rm release-notes/heading.md

"$script" add v1.1.0 2> /dev/null
notes="$("$script" notes v1.1.0)"
# The release notes first, then the list, breaking changes at its top. The
# notes are in the section now, and their files are gone.
[[ "$notes" == "$want"* ]] || fail "the notes of v1.1.0 do not start with its release notes:"$'\n'"$notes"
[ "$(ls release-notes)" = "README.md" ] || fail "add left the release notes in release-notes"
has "$notes" "- **api:** drop the old widget $(link 5)"
lacks "$notes" "POST /v1/old is gone."
has "$notes" "- need a new runner $(link 6)"
has "$notes" "### Features"
has "$notes" "- **api:** add a widget $(link 2)"
has "$notes" "### Fixes"
has "$notes" "- **cli:** mend the widget $(link 4)"
has "$notes" "**Full changelog**: <https://github.com/ikitana/holaclaw/compare/v1.0.0...v1.1.0>"
lacks "$notes" "tidy up"
lacks "$notes" "not a conventional commit"
lacks "$notes" "add the first thing"
lacks "$notes" "## v1"
[ "$(grep -cF "drop the old widget" <<< "$notes")" = 1 ] || fail "a breaking change is listed twice in:"$'\n'"$notes"

# The older section is still there, below the new one, and still its own.
[ "$(grep -n '^## ' CHANGELOG.md | cut -d' ' -f2 | xargs)" = "v1.1.0 v1.0.0" ] ||
  fail "sections are not v1.1.0 then v1.0.0 in:"$'\n'"$(cat CHANGELOG.md)"
notes="$("$script" notes v1.0.0)"
has "$notes" "- add the first thing"
lacks "$notes" "widget"

# A tag that another one starts with has its own notes.
refuses "no notes for v1.1.00" notes v1.1.00

# A PR merged after the section was written is missing from it, listed or
# not: the release is refused until it has an entry, in any words.
commit "fix(api): mend it again (#7)"
commit "feat: add a gadget (#8)"
commit "chore: tidy up again (#9)"
commit "docs: explain the gadget"
refuses "lacks #7 #8:" notes v1.1.0
"$script" notes v1.0.0 > /dev/null || fail "the notes of v1.0.0 need the PRs of v1.1.0"
awk -v fix="- the widget stays mended $(link 7)" -v feat="- a gadget $(link 8)" '
  { print }
  /^### Features/ { getline; print; print feat }
  /^### Fixes/ { getline; print; print fix }
' CHANGELOG.md > CHANGELOG.md.new
mv CHANGELOG.md.new CHANGELOG.md
has "$("$script" notes v1.1.0)" "- the widget stays mended $(link 7)"
# The same for a release note merged after the section was written.
printf '#### Gizmos\n\nTry gizmo add.\n' > release-notes/gizmo.md
refuses "lacks release-notes/gizmo.md:" notes v1.1.0
"$script" notes v1.0.0 > /dev/null || fail "the notes of v1.0.0 need the release notes of v1.1.0"
rm release-notes/gizmo.md
# The same once the release is tagged, and a PR merged after the tag belongs
# to the next release.
git tag v1.1.0
"$script" notes v1.1.0 > /dev/null || fail "the notes of v1.1.0 fail once it is tagged"
commit "feat: add a gizmo (#10)"
printf '#### Gizmos\n\nTry gizmo add.\n' > release-notes/gizmo.md
"$script" notes v1.1.0 > /dev/null || fail "the notes of v1.1.0 need a PR or a release note merged after it"
# A release with no release notes has only the list.
"$script" add v1.2.0 2> /dev/null
git commit -q --allow-empty -m "chore: start again"
"$script" add v1.3.0 2> /dev/null
lacks "$("$script" notes v1.3.0)" "### Release notes"
"$script" notes v1.0.0 > /dev/null || fail "the notes of v1.0.0 fail once v1.1.0 is tagged"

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
bad_subject "the PR title is a breaking change" v1.0.0..v1.1.0-rc1 "feat!: drop the gadget"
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
echo "changelog-test: ok"
