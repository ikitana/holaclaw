# Release notes

What the people who run HolaClaw should hear about the next release, written
with each change and merged in the same PR. `just changelog` moves the notes
that wait here to the top of the release's section of `CHANGELOG.md`, above
the list of changes, and the release workflow publishes that section
([DEVELOPMENT.md](../DEVELOPMENT.md), "Releasing").

## When a change gets one

- It is breaking: a working setup behaves differently after the upgrade (a
  removed or renamed config key, flag, endpoint or event, a changed default).
  CI fails a PR with `!` in its title or in a commit and no note.
- It asks the reader to do something: migrate, change a setting, stop using
  what is now deprecated.
- It adds something they would want to try and would not find from one line
  of the changelog.

Most changes get none: a fix says enough in its changelog entry, and a
refactor, a test or a CI change says nothing to a user.

## Format

One file per change, `release-notes/<short-name>.md`, named as the branch is:

```markdown
#### Guests are denied every tool class by default

A guest's turn could ask for an approval before. It is now denied unless the
policy allows the class: set `policy.guest.<class>` to `allow` for each class
guests should keep.
```

- The first line is a `####` title that states the change. No heading above
  `####` anywhere in the file.
- Then one to three short paragraphs for someone upgrading: what changes for
  them and what to do, with the exact key, flag or command. Not how the code
  changed.
- Synthetic examples only: no real names, hosts or credentials.

The notes of a release are printed in the order of their file names. Edit the
section in `CHANGELOG.md` to reorder or reword them when the release is
prepared.
