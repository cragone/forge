#!/usr/bin/env bash
# Run every check locally. This repo does not use GitHub Actions.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "== gofmt"
unformatted="$(git ls-files -z "*.go" | xargs -0 gofmt -l)"
if [ -n "$unformatted" ]; then
  echo "not gofmt-clean:"
  echo "$unformatted"
  exit 1
fi

echo "== go vet"
go vet ./...

echo "== go test"
go test -count=1 ./...

echo "== nix build"
nix --extra-experimental-features 'nix-command flakes' build .#default --no-link

echo "== nix flake check"
nix --extra-experimental-features 'nix-command flakes' flake check

echo "all checks passed"
