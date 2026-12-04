#!/usr/bin/env bash
# Tests scripts/changelog.sh and cliff.toml against a throwaway repository
# of synthetic commits. `just changelog-test` runs it.
set -euo pipefail

script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/changelog.sh"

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

printf '%s\n' "$first" > CHANGELOG.md
before="$(cat CHANGELOG.md)"

refuses "no notes for v1.1.0" notes v1.1.0
refuses "already has v1.0.0" add v1.0.0
refuses "pre-release" add v1.1.0-rc2
refuses "not of the form" add 1.1.0
refuses "not of the form" notes "v1.1"
refuses "unknown command" remove v1.1.0
refuses "usage" notes
[ "$(cat CHANGELOG.md)" = "$before" ] || fail "a refused command changed CHANGELOG.md"

"$script" add v1.1.0 2> /dev/null
notes="$("$script" notes v1.1.0)"
[ "$(head -n1 <<< "$notes")" = "### Breaking changes" ] || fail "breaking changes are not first in:"$'\n'"$notes"
has "$notes" "- **api:** drop the old widget $(link 5)"
has "$notes" "  POST /v1/old is gone."
has "$notes" "  Use POST /v1/new instead."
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

if [ "$failed" -ne 0 ]; then
  exit 1
fi
echo "changelog-test: ok"
