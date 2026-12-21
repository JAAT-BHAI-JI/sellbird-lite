# sellbird-lite

Ultra-lightweight Go outreach platform (`sellbird 0.5.0-go`) with an embedded web dashboard, SQLite persistence (`modernc.org/sqlite`), Termux/Android TLS & DNS support, and a stdio MCP server for coding agents (`pi`, `omp`, `opencode`, `antigravity`, `claude`).

## Features

- **Single static binary** — embeds `web/`, `prompts/`, `skills/`, `sellbird.yaml`, and `.env.example` via `go:embed`.
- **Zero-CGO SQLite** — uses `modernc.org/sqlite` for portable builds across Linux, macOS, and Android/Termux (`GOOS=android GOARCH=arm64`).
- **Termux-friendly networking** — automatically configures `SSL_CERT_FILE` and fallback DNS resolution when `/etc/resolv.conf` is absent.
- **Full CLI + Web Dashboard + MCP** — run autonomous heartbeat cycles, manage an approval-gated outbox, or expose tools over stdio MCP.

## Quickstart

### Download prebuilt binary

Grab the latest binary (`linux-amd64`, `linux-arm64`, or `android-arm64`) from [Releases](https://github.com/JAAT-BHAI-JI/sellbird-lite/releases):

```bash
# Example (Android/Termux ARM64)
curl -fsSL -o ~/.local/bin/sellbird-lite \
  https://github.com/JAAT-BHAI-JI/sellbird-lite/releases/latest/download/sellbird-lite-android-arm64
chmod +x ~/.local/bin/sellbird-lite
```

### Build from source

Requires Go 1.24+:

```bash
git clone https://github.com/JAAT-BHAI-JI/sellbird-lite.git
cd sellbird-lite
go mod tidy
go build -ldflags="-s -w" -o sellbird-lite .
```

Cross-compile for Android/Termux (ARM64):

```bash
./build.sh
```

### Configure

```bash
cp .env.example .env
# Edit .env with your email provider and optional API keys
./sellbird-lite setup
```

Or train on your product website to generate `sellbird.local.yaml`:

```bash
./sellbird-lite train https://example.com
```

## CLI Commands

Core commands:
- `sellbird-lite setup` — Interactive configuration wizard
- `sellbird-lite train <url>` — Crawl website and generate `sellbird.local.yaml` + skills
- `sellbird-lite dashboard [--port]` — Start embedded web dashboard (default `127.0.0.1:5555`)
- `sellbird-lite run` — Start autonomous heartbeat loop
- `sellbird-lite once` — Run a single heartbeat cycle and exit
- `sellbird-lite status` — Show pipeline summary
- `sellbird-lite mcp` — Run stdio MCP server for `pi`/`omp`/`opencode`/`antigravity`/`claude`

Pipeline & data commands:
- `discover` (`--provider osm|firecrawl|serper|dataforseo|tinyfish`)
- `profile`, `scout`, `write`, `send`, `replies`, `outbox`
- `signals`, `sending`, `warmup`, `import <file.csv>`
- `leads`, `mentions`, `social`, `suppressions`, `usage`, `recommended`, `version`

## Architecture

| Path | Role |
|---|---|
| `main.go` | Entrypoint, `go:embed` assets, Termux TLS/DNS bootstrap |
| `internal/cli` | CLI command router and flags |
| `internal/config` | `sellbird.yaml` + `.env` config loader and defaults |
| `internal/state` | SQLite schema, migrations, and state persistence |
| `internal/agents` | Scout, writer, sender, and reply-handler agents |
| `internal/brain` | LLM prompt loading and model calls |
| `internal/collectors` | Lead discovery, website profiling, and buying-signal collectors |
| `internal/verify` | Email pattern learning and verification |
| `internal/gate` | Pre-send safety checks, bounce limits, and quiet-hours gating |
| `internal/mail` | Gmail OAuth, Microsoft 365 OAuth, SMTP/IMAP, and external providers |
| `internal/loop` | Autonomous heartbeat runner |
| `internal/dashboard` | Embedded HTTP server and auth for `web/` |
| `internal/mcp` | Stdio MCP server for coding agents |
| `web/`, `prompts/`, `skills/` | Embedded dashboard UI, agent prompts, and sales playbooks |

## License

[MIT](LICENSE)
