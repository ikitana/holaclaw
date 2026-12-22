# Development

This project is not looking for external code contributions at this time.

```
nix develop -c just check        # build, vet, lint, test
nix develop -c just docs         # regenerate docs/reference
nix develop -c just docs-check   # fail on drift
nix develop -c just gen          # regenerate the API types and the query code
nix develop -c just gen-check    # fail on drift, or on a query that does not fit the schema
```

`docs/reference/*` is generated; do not edit it by hand.

## Database queries

A package keeps its SQL in `queries/*.sql`, next to the code that runs it.
[sqlc](https://sqlc.dev) reads the migrations in `internal/store/migrations`
as the schema, checks every query against it, and writes the Go for them in a
`<package>db` directory. A wrong column name, argument count or result type
fails `just gen`, not a request at run time.

To add or change a query:

1. Edit the `.sql` file. A query starts with `-- name: GetTask :one`: a name
   and what it returns (`:one`, `:many`, `:exec` or `:execrows`).
2. Run `just gen` and commit the generated files with the query. They are
   never edited by hand.
3. Call the generated method: `taskdb.New(db).GetTask(ctx, id)`. `db` is the
   `*sql.DB` or the `*sql.Tx` at hand.

A new migration changes the schema the queries are checked against, so run
`just gen` after adding one too.

A package is listed in `sqlc.yaml`, one block each. sqlc is a tool of the dev
shell: the binary does not link it, and the build stays pure Go.

A few statements sqlc cannot check stay in Go, in the package's
`handwritten_sql.go`. Add to that file only when sqlc cannot express the
statement.

## Releasing

A release is a tag: push `vX.Y.Z` on a commit of `main`, or run the `release`
workflow (`.github/workflows/release.yml`) from `main` with the tag. Nothing
is prepared or committed for it. The workflow writes the notes of the GitHub
release from the history, in two parts, both written as the changes are
merged:

- The release notes: what users should hear about, in a file per change that
  its PR adds to `release-notes/` ([its README](release-notes/README.md) says
  when and how). Most changes have none; a breaking change must. A release
  prints the files added since the release before it.
- The list of changes, which [git-cliff](https://git-cliff.org) writes from
  the commit subjects on `main` (`cliff.toml`), so a PR title is an entry:
  `feat`, `fix`, `perf` and `docs` are listed, the other types only when
  they are breaking.

A subject that is not a Conventional Commit is left out of the list, so CI
checks the title and the commits of every PR, and that one with a breaking
change (`!` in a subject) adds a release note (`scripts/subjects.sh`,
`just subjects` for the commits of a branch).

`nix develop -c just release-notes vX.Y.Z` prints what a release tagged now
would say. To change it, fix it before the tag: reword a release note in a
PR, or edit the published release on GitHub afterwards. A pre-release
(`vX.Y.Z-rc1`) is written the same way and is not a boundary: its notes and
commits come again in the release it leads to.
[RELEASING.md](RELEASING.md) has every step.

Chromium and Xvfb are in the dev shell; tests that need them skip under
`-short` or when they are missing. Evals (`tools/eval`) drive the real agent
library and the browser executor against synthetic scenarios and sites, live
or recorded. **No private data goes to any model the harness can call**; see
`tools/eval/README.md`.
