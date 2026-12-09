# Development

This project is not looking for external code contributions at this time.

```
nix develop -c just check        # build, vet, lint, test
nix develop -c just docs         # regenerate docs/reference
nix develop -c just docs-check   # fail on drift
```

`docs/reference/*` is generated; do not edit it by hand.

## Releasing

`CHANGELOG.md` has one section per release, and the release workflow
(`.github/workflows/release.yml`) publishes that section as the notes of the
GitHub release. A section has two parts, and both are written as the changes
are merged:

- The release notes: what users should hear about, in a file per change that
  its PR adds to `release-notes/` ([its README](release-notes/README.md) says
  when and how). Most changes have none; a breaking change must.
- The list of changes, which [git-cliff](https://git-cliff.org) writes from
  the commit subjects on `main` (`cliff.toml`), so a PR title is an entry:
  `feat`, `fix`, `perf` and `docs` are listed, the other types only when
  they are breaking.

A subject that is not a Conventional Commit is left out of the list, so CI
checks the title and the commits of every PR, and that one with a breaking
change (`!` in a subject) adds a release note (`scripts/subjects.sh`,
`just subjects` for the commits of a branch).

1. `nix develop -c just changelog vX.Y.Z` adds the section of the release:
   the release notes that wait in `release-notes/`, whose files it removes,
   then the commits since the last release. Edit it to reorder or reword.
2. Merge it as `chore(release): vX.Y.Z`.
3. Tag that commit `vX.Y.Z` and push the tag, or run the workflow from `main`
   with the tag.

The workflow fails before it builds when `CHANGELOG.md` has no section for the
tag, or when a PR or a release note landed after step 1 and the section lacks
it. Add it by hand, or remove the section and run step 1 again. An entry can
be reworded, as long as it keeps the link to its PR. A pre-release
(`vX.Y.Z-rc1`) skips steps 1 and 2: it has no section, and its notes are the
release notes that wait and the commits since the last release.

Chromium and Xvfb are in the dev shell; tests that need them skip under
`-short` or when they are missing. Evals (`tools/eval`) drive the real agent
library and the browser executor against synthetic scenarios and sites, live
or recorded. **No private data goes to any model the harness can call**; see
`tools/eval/README.md`.
