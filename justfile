# Copyright (c) 2026 Jody Scott
# SPDX-License-Identifier: Apache-2.0

TACPLUS := env_var_or_default("TACPLUS_BIN", "tacplus")

default: gates

# Regenerate tacplus/ (not committed) with the compiler line tacplus.yaml pins.
# Generated code is never committed or edited by hand, so generation must
# leave every tracked file as it found it.
generate:
  #!/usr/bin/env bash
  set -euo pipefail
  if [[ -n "$(git ls-files tacplus)" ]]; then
    echo "generate: tacplus/ is generated and must not be committed" >&2; exit 1
  fi
  before="$(git diff HEAD | sha256sum)"
  {{TACPLUS}} build --tag latest
  if [[ "$(git diff HEAD | sha256sum)" != "$before" ]]; then
    echo "generate: tacplus build changed tracked files:" >&2; git status --short >&2; exit 1
  fi

# go.mod and go.sum must already be tidy for the generated code.
check-generated: generate
  #!/usr/bin/env bash
  set -euo pipefail
  before="$(cat go.mod go.sum | sha256sum)"
  go mod tidy
  if [[ "$(cat go.mod go.sum | sha256sum)" != "$before" ]]; then
    echo "check-generated: go.mod/go.sum are not tidy for the generated code (go mod tidy changed them)" >&2; exit 1
  fi

build: generate
  #!/usr/bin/env bash
  set -euo pipefail
  unformatted="$(gofmt -l cmd internal)"
  if [[ -n "$unformatted" ]]; then
    echo "build: gofmt -l reports: $unformatted" >&2; exit 1
  fi
  go build ./...
  go vet ./...

test: build
  go test ./...

# The release scripts (.github/workflows/release.yml) against scratch repositories and a fake docker.
release-test:
  ci/release_test.sh

# The release image's binary, for each of its platforms (the Dockerfile COPYs bin/coop-linux-${TARGETARCH}):
# the release pipeline ships what the gates built, and they run on one machine, so they build it for every
# platform, not their runner's alone. The flags are ci/release-binaries.sh's.
binaries: generate
  #!/usr/bin/env bash
  set -euo pipefail
  for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags="-s -w" -o "bin/coop-linux-$arch" ./cmd/coop
  done

# The gates every change passes before it is pushed.
gates: check-generated test release-test binaries

clean:
  rm -rf tacplus coop bin
