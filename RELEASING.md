# How a release is handled

A release has two stages. The first happens in every PR, and the second is
the `release` workflow on GitHub Actions, started by a tag. Nothing is
prepared or committed by hand in between.

| Stage | When | Who | Result |
| --- | --- | --- | --- |
| 1. Collect | every PR merged to `main` | the PR's author, checked by CI | a commit subject, and sometimes a release note file |
| 2. Publish | the tag is pushed | `.github/workflows/release.yml` | the GitHub release with its notes, its files and the container images |

## 1. Collect: what each PR adds

Each PR leaves up to two things on `main`.

**An entry in the list of changes, always.** The commit that lands is a Conventional Commit
subject, usually the PR's title followed by its number:

```text
feat(api): add a widget (#80)
```

Its type decides whether it is listed in the release:

| Type | Listed under |
| --- | --- |
| `feat` | Features |
| `fix` | Fixes |
| `perf` | Performance |
| `docs` | Documentation |
| `refactor`, `test`, `build`, `ci`, `chore` | not listed |
| any type with `!` | Breaking changes |

**A release note, sometimes.** A change that users should hear more about
than one line adds a file, `release-notes/<short-name>.md`, in the same PR:

```markdown
#### Widgets can be shared

A widget can now be shared with another person: `holaclaw widget share <id>`.
```

A change gets a note when it is breaking, when it asks the reader to do
something, or when it adds something they would want to try. Most changes get
none. [release-notes/README.md](release-notes/README.md) has the criteria and
the format.

**What CI checks on the PR** (`.github/workflows/subjects.yml`, which runs
`scripts/subjects.sh`):

- The title and every commit are Conventional Commit subjects. Any other
  subject would be left out of the release notes without a word.
- A PR with `!` in its title or in a commit adds a release note file.

Whether a change that is not breaking deserves a note is a judgement that no
check makes: the author and the reviewer decide.

## 2. Publish: the release workflow

Between two releases, what waits for the next one is the commits since the
last release tag and the files added to `release-notes/` since then. To see
what `v1.3.0` would say if it were tagged now:

```
nix develop -c just release-notes v1.3.0
```

To change it, do it before the tag: reword a release note in a PR, or rename
its file to reorder it. A commit subject on `main` is not changed.

Then push the tag `v1.3.0` on a commit of `main`, or run the `release`
workflow from `main` with the tag as its input. The workflow has three jobs.

### `build`

1. Resolves the tag and checks that it has the form `vX.Y.Z` or
   `vX.Y.Z-suffix`, and that an existing tag points at the commit being
   built.
2. Writes the notes of the release, **before anything is built**, with
   `scripts/release-notes.sh v1.3.0`, and uploads them as the `release-notes`
   artifact:

   ```markdown
   ### Release notes

   #### Widgets can be shared

   A widget can now be shared with another person: `holaclaw widget share <id>`.

   ### Breaking changes

   - **api:** drop the old widget ([#82](https://github.com/ikitana/holaclaw/pull/82))

   ### Features

   - **api:** add a widget ([#80](https://github.com/ikitana/holaclaw/pull/80))

   ### Fixes

   - **cli:** mend the widget ([#81](https://github.com/ikitana/holaclaw/pull/81))

   **Full changelog**: <https://github.com/ikitana/holaclaw/compare/v1.2.0...v1.3.0>
   ```

   The release notes are the files that the tagged commit has in
   `release-notes/` and `v1.2.0` does not, in the order of their names. The
   list below them is written by git-cliff (`cliff.toml`) from the commit
   subjects since `v1.2.0`. A release with no commit to list has the link
   alone. The release stops here when a release note does not start with a
   `####` title or has a higher heading: fix the file in a PR and tag the
   new commit.
3. Builds the binaries, copies the systemd units and `install.sh`, and writes
   `SHA256SUMS`. When the release has release notes, they are also a file of
   the release, `RELEASE_NOTES.md`: the release notes alone, without their
   heading and without the list of changes. A release with no release notes
   has no such file. Tools that show the notes of several releases read it,
   as the bump of holaclaw in `holaclaw-desktop` does.
4. Builds and pushes the container images to `ghcr.io`
   (`scripts/container-images.sh`), tagged `v1.3.0` and `v1.3.0-slim`.

### `sign`

Signs every file and every image that `build` made, keyless with cosign,
verifies the signatures, and uploads them. It builds nothing.

### `publish`

1. Creates the GitHub release `v1.3.0` with the files, their signatures, and
   the `release-notes` artifact as its notes (`gh release create
   --notes-file`).
2. Moves the `latest` and `slim` image tags to the new images.

Only a release moves `latest` and `slim`. For each push to `main`, the
`main-images` workflow also builds, signs and pushes images. It tags them
`main` and `main-slim` only.

The releases page on GitHub is the changelog: the repository keeps no
`CHANGELOG.md`. The notes of a published release are edited there. That does
not change its `RELEASE_NOTES.md`, which is signed with the other files.

## After a release

Nothing. The release note files stay in `release-notes/`: the next release
takes only the files added after this one's tag, so an older file that is
edited or removed changes no release. They can be removed in any later PR.

## Pre-releases

A tag with a suffix, such as `v1.3.0-rc1`, is published as a pre-release.

- Its notes are written the same way: the release notes added since the last
  release, then the commits since then.
- A pre-release tag is not a boundary: the same notes and commits appear
  again in `v1.3.0`.
- The `latest` and `slim` image tags do not move.

## Where each part lives

| File | What it does |
| --- | --- |
| `release-notes/*.md` | the release notes, one file per change |
| `release-notes/README.md` | when a change gets a note, and its format |
| `cliff.toml` | how git-cliff turns commit subjects into the list |
| `scripts/release-notes.sh` | prints the notes of a release from the history |
| `scripts/subjects.sh` | the checks on a PR's subjects and breaking changes |
| `scripts/release-notes-test.sh` | tests of both scripts, run by `just release-notes-test` |
| `.github/workflows/subjects.yml` | runs `scripts/subjects.sh` on every PR |
| `.github/workflows/release.yml` | builds, signs and publishes a release |
| `.github/workflows/main-images.yml` | builds, signs and tags the `main` and `main-slim` images |
| `scripts/container-images.sh` | builds the container images and pushes them by digest, for the two workflows |
