# Run inside the dev shell: `nix develop -c just <recipe>`
default: check

build:
    go build ./...

vet:
    go vet ./...

lint:
    golangci-lint run ./...

test:
    go test ./...

# Skips the slow tests (real Chromium, docgen, benches). CI runs only the
# short variants; run `just test` locally for the full suite.
test-short:
    go test -short ./...

# The race detector needs CGO; CI runs this as a separate job.
test-race:
    CGO_ENABLED=1 go test -race ./...

test-race-short:
    CGO_ENABLED=1 go test -short -race ./...

check: build vet lint test

bin:
    go build -trimpath -ldflags "-s -w" -o bin/holaclaw ./cmd/holaclaw

# Regenerate the API types from api/openapi.yaml, and the query code from
# each package's queries/*.sql (sqlc.yaml).
gen:
    oapi-codegen -config internal/api/gen/cfg.yaml api/openapi.yaml
    sqlc generate

# Fails when generated code is stale, or a query does not fit the schema.
gen-check: gen
    #!/usr/bin/env bash
    set -euo pipefail
    paths=(internal/api/gen ':(glob)internal/**/*db/*.go')
    git diff --exit-code -- "${paths[@]}"
    new="$(git ls-files --others --exclude-standard -- "${paths[@]}")"
    [ -z "$new" ] || { echo "generated but not committed:"; echo "$new"; exit 1; }

# Static release binaries (pure Go, no CGO).
release version="dev":
    mkdir -p dist
    for arch in amd64 arm64; do \
      CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath \
        -ldflags "-s -w -X holaclaw/internal/daemon.Version={{version}}" \
        -o dist/holaclaw-linux-$arch ./cmd/holaclaw; \
    done

# Print the notes that the release workflow would publish for a release
# (vX.Y.Z) tagged now (DEVELOPMENT.md, "Releasing").
release-notes version:
    scripts/release-notes.sh {{version}}

# Fail on a commit that is not a Conventional Commit subject, or on a
# breaking change without a release note (AGENTS.md).
subjects range="origin/main..HEAD":
    scripts/subjects.sh {{range}}

# Tests scripts/release-notes.sh, scripts/subjects.sh and cliff.toml on a
# throwaway repository. Lints scripts/container-images.sh.
release-notes-test:
    shellcheck scripts/release-notes.sh scripts/subjects.sh scripts/release-notes-test.sh scripts/container-images.sh
    scripts/release-notes-test.sh

# Regenerate docs/reference from schema and code (ARCHITECTURE.md §7).
docs:
    go run ./tools/docgen --out docs/reference

# Fails on drift between docs/reference and what the generator produces now,
# without touching the working tree.
docs-check:
    #!/usr/bin/env bash
    set -euo pipefail
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' EXIT
    go run ./tools/docgen --out "$tmp"
    diff -ru docs/reference "$tmp"

# Replay the recorded guard evals offline (no network, no key).
eval-guard:
    go run ./tools/eval guard --model deepseek-v4.1-flash --paid
    go run ./tools/eval guard --api decisions --model jev-guard --paid

# Replay the recorded taint-scorer evals offline (no network, no key).
eval-taint:
    go run ./tools/eval taint --model jev-guard --paid

# The browser benchmark (tools/eval/README.md). With no arguments it replays
# the recordings offline; any flag is passed through, e.g.
# `just eval-browser --mode live --paid --model qwen4-35b-a3b --difficulty hard`.
eval-browser *args:
    go run ./tools/eval browser {{args}}

# Dev-only live view of the browser sidecar's screencast, straight off its
# unix socket (no daemon, no auth). addr="0.0.0.0:8090" to reach it from
# another machine on your network.
browserstream addr="127.0.0.1:8090":
    go run ./tools/browserstream --addr {{addr}}

# End-to-end tests of deploy/install.sh in throwaway Debian machines with
# Docker, Podman or neither (deploy/test/install-e2e.sh). Needs a rootful
# Docker. `just install-e2e podman-rootless` runs one scenario.
install-e2e *scenarios:
    deploy/test/install-e2e.sh {{scenarios}}
