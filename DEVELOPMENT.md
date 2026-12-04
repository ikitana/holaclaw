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
GitHub release. [git-cliff](https://git-cliff.org) writes it from the commit
subjects on `main` (`cliff.toml`), so a PR title is a changelog entry: `feat`,
`fix`, `perf` and `docs` are listed, the other types only when they are
breaking.

1. `nix develop -c just changelog vX.Y.Z` adds the section of the release,
   from the commits since the last one. Edit it if an entry needs more words.
2. Merge it as `chore(release): vX.Y.Z`.
3. Tag that commit `vX.Y.Z` and push the tag, or run the workflow from `main`
   with the tag.

The workflow fails before it builds when `CHANGELOG.md` has no section for the
tag. A pre-release (`vX.Y.Z-rc1`) skips steps 1 and 2: it has no section, and
its notes are the commits since the last release.

A breaking change (`!` in the subject) is listed first. To say what a user has
to do about it, end the message of the commit that lands on `main` with a
`BREAKING CHANGE: ...` footer: its text is printed under the entry.

Chromium and Xvfb are in the dev shell; tests that need them skip under
`-short` or when they are missing. Evals (`tools/eval`) drive the real agent
library and the browser executor against synthetic scenarios and sites, live
or recorded. **No private data goes to any model the harness can call**; see
`tools/eval/README.md`.
