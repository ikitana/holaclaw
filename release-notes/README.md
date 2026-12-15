# Release notes

What the people who run HolaClaw should hear about a release, written with
each change and merged in the same PR. The release workflow prints the notes
added since the last release at the top of the release on GitHub, above the
list of changes ([DEVELOPMENT.md](../DEVELOPMENT.md), "Releasing"), and adds
them to the files of the release as `RELEASE_NOTES.md`.

The files stay here after their release. A release takes only the ones it
adds, so an older note that is edited or removed changes no release.

## When a change gets one

- It is breaking: a working setup behaves differently after the upgrade (a
  removed or renamed config key, flag, endpoint or event, a changed default).
  CI fails a PR with `!` in its title or in a commit and no note.
- It asks the reader to do something: migrate, change a setting, stop using
  what is now deprecated.
- It adds something they would want to try and would not find from one line
  of the list of changes.

Most changes get none: a fix says enough in its entry of the list, and a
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

The notes of a release are printed in the order of their file names.
`just release-notes vX.Y.Z` prints what a release tagged now would say.
