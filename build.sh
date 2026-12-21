#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

mkdir -p dist
go version
go vet ./...
go test -v ./...
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build -ldflags="-s -w" -o dist/sellbird-android-arm64 .
ls -lh dist/sellbird-android-arm64
