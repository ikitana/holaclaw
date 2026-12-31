# Working on HolaClaw

The [ARCHITECTURE.md](ARCHITECTURE.md) maps the project and links
the doc for each part. Read it to understand how the project is
structured and implemented. Use the links in the ARCHITECTURE.md
file to deep dive into the topic you need to work on.

## Building and testing

- Pure Go, no CGO. Run everything through the dev shell:
  `nix develop -c <cmd>` (ignore the "Git tree is dirty" warning).
- `nix develop -c just check` builds, vets, lints and tests everything.
  `just test-short` skips the slow tests (real Chromium, docgen, benchmarks).
- Tests are mandatory, failure paths included. Use `httptest` servers and
  fixtures: **no real network calls, and never read or print `.env`**.
- After changing the config schema, the CLI, the API spec or the event types,
  regenerate the reference docs with `just docs` (and the API code with
  `just gen`); `just docs-check` and `just gen-check` fail on stale output.

## Models and data

- No private data goes to any model during development, free models above
  all: only synthetic scenarios and fixtures. Never HolaClaw or customer code,
  real conversations, names, credentials or repository contents.
- Prefer free models for checks; report any paid spend.

## Changing the code

- Minimal: no config keys, tools, endpoints or features beyond what the task
  needs. Every addition justifies its prompt tokens and config keys.
- Match the comment density, naming and idiom of the surrounding code.
- Delete code a change makes obsolete, and update the comments and docs it
  makes stale. Docs describe current behaviour, never planned work.
- New dependencies need a reason; prefer the standard library.
- The contracts are shared by many packages: `internal/event`,
  `internal/provider/{provider,decide,image}.go`,
  `internal/tool/{tool,policy}.go`, `internal/store/store.go` and its
  migrations, `internal/memory/memory.go`, `internal/channel/channel.go`,
  `internal/agent/contract.go` and `internal/tokens`. Change them
  deliberately, and keep the stability contract
  ([ARCHITECTURE.md §7](ARCHITECTURE.md#7-stability-contract)).
- Do not commit, push or rewrite history unless you are asked to.
- Write commit messages in the [Conventional Commits](https://www.conventionalcommits.org/)
  format (`feat: ...`, `fix(scope): ...`).
- The subject that lands on `main` (the PR title, on a squash merge) is the
  release's entry in its notes ([DEVELOPMENT.md](DEVELOPMENT.md), "Releasing").
  Write it for someone upgrading: what changes for them, not how the code
  changed.
- The type decides whether it is listed: `feat`, `fix`, `perf` and `docs`
  are, the rest are not. Pick it by what a user sees, not by what the diff
  looks like.
- A change that users should hear more about than one line gets a release
  note, `release-notes/<short-name>.md`, in the same PR: it asks them to do
  something, or adds something they would want to try. Most changes get
  none. [release-notes/README.md](release-notes/README.md) has the criteria
  and the format.
- A change that makes a working setup behave differently (a removed or
  renamed config key, flag, endpoint or event, a changed default) is
  breaking: `!` in the subject, and a release note that says what to do
  about it. CI fails a breaking change without one.
- Do not add AI attribution anywhere: no `Co-Authored-By: Claude ...` or
  similar trailers on commits, and no "Generated with ..." footers or other
  AI credits in issues, pull requests, comments or reviews.

## Text that a model reads

Write tool descriptions and instructions to agents in Simplified Technical
English ([ASD-STE100](https://www.asd-ste100.org/)). This applies to the
description in each `Spec()`, the parameter descriptions, the prompts and
the text of a tool result that tells the model what to do.

- Write one instruction per sentence, in the active voice.
- Keep a sentence to 20 words for an instruction and 25 for a description.
- Keep the subject, the verb and the articles. Do not drop words to save
  tokens.
- Use one word for one thing, and the same word each time.
- Do not use phrasal verbs or semicolons.

A built-in tool description must also fit in 100 tokens
([docs/context.md](docs/context.md)), which `TestSchemaSizes` checks.

## Documentation

The documentation lives under `docs/`. This documentation targets end
users so it should be easy to read, useful, and relevant. You can use
it as a reference when you need to deep dive into a topic. ARCHITECTURE.md
links to these files.

Any time you implement a change, check if you need to edit the docs or
add new information.

When writing docs, follow these rules:

- Consider which information is relevant to end users. Not each code change
  requires to be documented.
- Be concise without writing compacted paragraphs. Make it easy to read.
  For example, prefer 2 complete phrases than compacting and joining them
  using ";".
- Keep the documentation up to date. If the code changed something about a
  topic, review the associated documentation it's updated.
- Use a friendly tone, like you are teaching our users how to use HolaClaw.
- Keep the documentation style consistent, but prioritize these rules over
  existing docs.
