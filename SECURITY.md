# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in `sellbird-lite`, please **do not** open a public GitHub issue.

Instead, report it privately via GitHub Security Advisories (or contact the maintainer directly) with:
- A description of the issue and affected component
- Steps to reproduce
- Any suggested fix or mitigation

## Credential Handling

- Store all API keys and OAuth credentials in `.env` or `data/` (both gitignored).
- Never hardcode tokens, passwords, or private emails in `sellbird.yaml` or source files.
