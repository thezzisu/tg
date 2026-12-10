---
name: mcp-setup
description: Configure, test, and troubleshoot tg's built-in read-only MCP server for local coding agents (stdio) or remote web clients (Tailscale + OAuth HTTP). Use when the user wants to connect Telegram chat history to Claude Desktop, Claude Code, Codex, Cursor, or ChatGPT MCP connectors.
allowed-tools: Bash(tg:*)
---

# tg mcp-setup workflow

`tg` ships a zero-dependency MCP server inside the binary with both local `stdio` and OAuth-protected remote HTTP modes.

## 1. Verify `tg` health first

Before configuring an MCP client, confirm local keys and databases are readable:

```bash
tg doctor
tg mcp call diagnose
tg mcp call list_sessions '{"query":""}'
```

`tg mcp call <tool> [<json> | -]` executes the exact MCP tool handler once and prints the JSON result (`exit 0` on success, `exit 1` on tool `isError`, `exit 2` on invalid arguments).

## 2. Local MCP (`stdio`)

For Claude Desktop, Claude Code, Codex, or Cursor on the same machine:

```json
{
  "mcpServers": {
    "tg": {
      "command": "/absolute/path/to/tg",
      "args": ["mcp", "stdio"]
    }
  }
}
```

Tip: use the full path from `which tg` (macOS/Linux) or `(Get-Command tg).Source` (Windows) so GUI apps with a minimal `PATH` always find the binary. Since `tg` embeds its own SQLCipher, HEVC, and voice decoders, no extra `PATH` entries are needed for media tools.

## 3. Remote MCP (`init` + `serve`)

For remote clients such as ChatGPT on the web, `tg mcp serve` listens only on loopback (`127.0.0.0/8`) or Tailscale (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`) behind your HTTPS reverse proxy and protects access with built-in OAuth 2.1 + PKCE and an owner passphrase (>= 16 chars):

```bash
read -rs P
printf '%s\n' "$P" | tg mcp init \
  --public-url https://mcp.example.com \
  --listen 100.64.0.5:8765 \
  --trusted-proxy 100.64.0.9 \
  --passphrase-stdin
unset P

tg mcp serve
```

Preview what remote clients are allowed to see under `~/.tg/mcp/config.json`:

```bash
tg mcp call list_sessions '{}' --remote-policy
tg mcp status
tg mcp audit --since 1d
```
