# How a release is handled

A release has three stages. The first happens in every PR, the second is done
by hand when a version is ready, and the third is the `release` workflow on
GitHub Actions.

| Stage | When | Who | Result |
| --- | --- | --- | --- |
| 1. Collect | every PR merged to `main` | the PR's author, checked by CI | a commit subject, and sometimes a release note file |
| 2. Prepare | a version is ready | a maintainer, with `just changelog` | the version's section in `CHANGELOG.md` |
| 3. Publish | the tag is pushed | `.github/workflows/release.yml` | the GitHub release, its files and the container images |

## 1. Collect: what each PR adds

Nothing is written to `CHANGELOG.md` between releases. Each PR leaves up to
two things on `main`.

**A changelog entry, always.** The commit that lands is a Conventional Commit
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
  subject would be left out of the changelog without a word.
- A PR with `!` in its title or in a commit adds a release note file.

Whether a change that is not breaking deserves a note is a judgement that no
check makes: the author and the reviewer decide.

## 2. Prepare: the section of the version

Between two releases, what waits for the next one is the commits since the
last release tag and the files in `release-notes/`. To prepare `v1.3.0`:

1. Run `nix develop -c just changelog v1.3.0`. It adds a section at the top
   of `CHANGELOG.md` and removes the note files it used:

   ```markdown
   ## v1.3.0 (2027-01-12)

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

   The release notes are the content of the files, in the order of their
   names. The list below them is written by git-cliff (`cliff.toml`) from the
   commit subjects since `v1.2.0`.

2. Edit the section if needed: reorder the notes, reword an entry. An entry
   keeps the link to its PR.
3. Open a PR with the change to `CHANGELOG.md` and the removed note files,
   titled `chore(release): v1.3.0`, and merge it.

Older sections are never rewritten.

## 3. Publish: the release workflow

Push the tag `v1.3.0` on the commit merged in stage 2, or run the `release`
workflow from `main` with the tag as its input. The workflow has three jobs.

### `build`

1. Resolves the tag and checks that it has the form `vX.Y.Z` or
   `vX.Y.Z-suffix`, and that an existing tag points at the commit being
   built.
2. Writes the notes of the release, **before anything is built**, with
   `scripts/changelog.sh notes v1.3.0`. The release stops here when:

   | Condition | What happened |
   | --- | --- |
   | `CHANGELOG.md` has no `v1.3.0` section | stage 2 was skipped |
   | the section lacks a PR merged since `v1.2.0` | a PR landed after the section was written |
   | a file still waits in `release-notes/` | a note landed after the section was written |

   Otherwise the notes are the section without its heading, uploaded as the
   `release-notes` artifact.
3. Builds the binaries, copies the systemd units and `install.sh`, and writes
   `SHA256SUMS`.
4. Builds and pushes the container images to `ghcr.io`, tagged `v1.3.0` and
   `v1.3.0-slim`.

### `sign`

Signs every file and every image that `build` made, keyless with cosign,
verifies the signatures, and uploads them. It builds nothing.

### `publish`

1. Creates the GitHub release `v1.3.0` with the files, their signatures, and
   the `release-notes` artifact as its notes (`gh release create
   --notes-file`).
2. Moves the `latest` and `slim` image tags to the new images.

The page of the release on GitHub therefore shows the same text as the
`v1.3.0` section of `CHANGELOG.md`.

## Fixing a release that stopped at the notes

The fix is a second `chore(release)` PR, then the tag on its commit:

- **A PR is missing:** add its entry to the section by hand.
- **A note file still waits:** move its text under `### Release notes` in the
  section and remove the file.
- **Either:** or remove the section and run `just changelog v1.3.0` again,
  which loses the edits made by hand.

## Pre-releases

A tag with a suffix, such as `v1.3.0-rc1`, skips stage 2 and is published as
a pre-release.

- It has no section in `CHANGELOG.md`. The workflow writes its notes on the
  spot: the note files that wait, then the commits since the last release.
- No note file is removed, and a pre-release tag is not a boundary: the same
  notes and commits appear again in `v1.3.0`.
- The `latest` and `slim` image tags do not move.

## Where each part lives

| File | What it does |
| --- | --- |
| `release-notes/*.md` | the notes that wait for the next release |
| `release-notes/README.md` | when a change gets a note, and its format |
| `CHANGELOG.md` | one section per release |
| `cliff.toml` | how git-cliff turns commit subjects into the list |
| `scripts/changelog.sh` | `add` writes a section, `notes` prints and checks it |
| `scripts/subjects.sh` | the checks on a PR's subjects and breaking changes |
| `scripts/changelog-test.sh` | tests of both scripts, run by `just changelog-test` |
| `.github/workflows/subjects.yml` | runs `scripts/subjects.sh` on every PR |
| `.github/workflows/release.yml` | builds, signs and publishes a release |
