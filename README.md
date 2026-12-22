# sellbird-lite

**A self-hosted cold outreach engine in one static binary.** Finds companies, learns your product from your own website, drafts email, and holds every send for approval. Go + SQLite + an embedded dashboard + a stdio MCP server — no Postgres, no Docker, no SaaS account. Runs on a laptop, a $5 VPS, or Android/Termux.

![go](https://img.shields.io/badge/go-1.24%2B-00ADD8)
![license](https://img.shields.io/badge/license-MIT-green)
![storage](https://img.shields.io/badge/storage-SQLite%20zero--CGO-003B57)
![interface](https://img.shields.io/badge/interface-CLI%20%2B%20web%20%2B%20MCP-6e56cf)

```bash
# Android/Termux arm64 — linux-amd64 and linux-arm64 builds are in Releases too
curl -fsSL -o ~/.local/bin/sellbird-lite \
  https://github.com/JAAT-BHAI-JI/sellbird-lite/releases/latest/download/sellbird-lite-android-arm64
chmod +x ~/.local/bin/sellbird-lite

sellbird-lite train https://yourproduct.com   # learn your product + generate skills
sellbird-lite setup                           # inbox, keys, sending rules
sellbird-lite dashboard                       # http://127.0.0.1:5555
```

## Why another outreach tool

Most of them want your prospect data in their database and your mailbox on their infrastructure. This one is a single file that owns its own SQLite database and talks to your inbox directly. It exists because the original Sellbird stack is heavier than a solo operator needs — this is the version that fits on a phone.

- **One binary, zero CGO** — `modernc.org/sqlite` and `go:embed` for `web/`, `prompts/`, `skills/`, and config. Cross-compiles cleanly to `linux-amd64`, `linux-arm64`, `android-arm64`.
- **Approval-gated by default** — the loop drafts; a human approves in the dashboard or via MCP. Pre-send checks cover do-not-contact lists, email verification status, quiet hours, and bounce limits.
- **Termux-aware networking** — sets `SSL_CERT_FILE` and falls back on DNS resolution when `/etc/resolv.conf` doesn't exist, which is the normal case on Android.
- **Agent-native** — `sellbird-lite mcp` exposes the pipeline over stdio JSON-RPC, so `pi`, `omp`, `opencode`, `antigravity`, or `claude` can drive it.

## The loop

```
discover → profile → scout → write → gate → approve → send → replies
```

| Stage | What happens |
|---|---|
| `discover` | Pull businesses from OSM, Firecrawl, Serper, DataForSEO, or Tinyfish |
| `profile` | Crawl each company site for free buying signals (platform, ads, pages) |
| `scout` | Pick prospects worth contacting and learn the email pattern |
| `write` | Draft in your voice using `skills/` playbooks and `prompts/` |
| `gate` | Do-not-contact, verification, quiet hours, bounce limits, style checks |
| `approve` | Human approves one item or the whole outbox |
| `send` | Send from your own inbox (SMTP/IMAP, Gmail, Microsoft 365) |
| `replies` | Read replies, classify, and route follow-ups |

## Build from source

Requires Go 1.24+.

```bash
git clone https://github.com/JAAT-BHAI-JI/sellbird-lite.git
cd sellbird-lite
go build -ldflags="-s -w" -o sellbird-lite .
./build.sh          # cross-compile matrix, including android/arm64
```

## Commands

```bash
sellbird-lite setup              # interactive config wizard
sellbird-lite train <url>        # crawl your site → sellbird.local.yaml + skills
sellbird-lite dashboard [--port] # embedded web UI (default 127.0.0.1:5555)
sellbird-lite run                # autonomous heartbeat loop
sellbird-lite once               # a single cycle, then exit
sellbird-lite status             # pipeline summary
sellbird-lite mcp                # stdio MCP server for coding agents
```

Pipeline: `discover`, `profile`, `scout`, `write`, `send`, `replies`, `outbox`, `signals`, `sending`, `warmup`, `import <file.csv>`, `leads`, `mentions`, `social`, `suppressions`, `usage`.

## MCP tools

`status` · `outbox` · `approve_outbox` · `discover` · `profile` · `prospects` · `signals` · `confirm_signals` · `mentions_check` · `suppressions`

```json
{"mcpServers": {"sellbird": {"command": "sellbird-lite", "args": ["mcp"]}}}
```

## Architecture

| Path | Role |
|---|---|
| `main.go` | Entrypoint, `go:embed` assets, Termux TLS/DNS bootstrap |
| `internal/cli` | Command router and flags |
| `internal/config` | `sellbird.yaml` + `.env` loading |
| `internal/state` | SQLite schema, migrations, persistence |
| `internal/agents` | Scout, writer, sender, reply handler |
| `internal/brain` | Prompt loading and model calls |
| `internal/collectors` | Discovery, website profiling, buying signals |
| `internal/verify` | Email pattern learning and verification |
| `internal/gate` | Pre-send safety, bounce limits, quiet hours |
| `internal/mail` | Gmail/M365 OAuth, SMTP/IMAP |
| `internal/loop` | Autonomous heartbeat runner |
| `internal/dashboard` | Embedded HTTP server and auth |
| `internal/mcp` | Stdio MCP server |
| `web/`, `prompts/`, `skills/` | Embedded UI, agent prompts, sales playbooks |

## Status

`0.5.0-go`, pre-1.0. The core loop, gate, dashboard, and MCP server work end to end; schemas and flags can still move. Bring your own model key and inbox, and start with `--dry-run` where a command offers it.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) and [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE)
