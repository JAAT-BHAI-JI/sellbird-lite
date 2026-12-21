# Contributing to sellbird-lite

Thank you for your interest in contributing!

## Development Setup

1. Install Go 1.24 or newer.
2. Clone the repository and run tests:
   ```bash
   go vet ./...
   go test ./...
   ```
3. Never commit `.env`, `sellbird.local.yaml`, OAuth tokens (`gmail_token.json`, `m365_token.json`), or SQLite database files.

## Pull Requests

- Keep PRs focused and include tests for new behavior (`sellbird_test.go` or package-level `*_test.go`).
- Ensure `go vet ./...` and `go test ./...` pass before submitting.
