# MCP Server Integration

`tg` includes a read-only Model Context Protocol (MCP) server in the same binary, exposing eight tools:

- `list_sessions`
- `list_unread`
- `read_messages`
- `search_messages`
- `query_messages`
- `list_members`
- `get_media`
- `diagnose`

## Local Clients (`tg mcp stdio`)

For desktop and coding agents on the same machine (Claude Desktop, Claude Code, Codex, Cursor), use `stdio`—no network port and no authentication required:

```json
{
  "mcpServers": {
    "tg": {
      "command": "tg",
      "args": ["mcp", "stdio"]
    }
  }
}
```

Test any MCP tool directly from the shell without writing JSON-RPC framing using `tg mcp call`:

```bash
tg mcp call diagnose
tg mcp call list_sessions '{"query":"Alice"}'
echo '{"session":"team@chatroom","friends_only":true}' | tg mcp call list_members -
```

## Remote Clients (`tg mcp init` + `tg mcp serve`)

To expose read-only tools to a remote web client (such as ChatGPT custom MCP connectors) while keeping all databases on your machine:

1. Initialize remote config and set an owner passphrase (at least 16 characters) over stdin:

```bash
read -rs P
printf '%s\n' "$P" | tg mcp init \
  --public-url https://mcp.example.com \
  --listen 100.64.0.5:8765 \
  --trusted-proxy 100.64.0.9 \
  --passphrase-stdin
unset P
```

2. Start the server (binds only loopback or Tailscale `100.64.0.0/10` / `fd7a:115c:a1e0::/48` addresses, never `0.0.0.0`):

```bash
tg mcp serve
```

3. Manage clients and audit calls:

```bash
tg mcp status
tg mcp audit --since 7d      # logs tool names and arg shapes only, never message text
tg mcp revoke --client <id>
tg mcp revoke --all
```

## Remote Privacy Policy (`~/.tg/mcp/config.json`)

Remote mode enforces conservative defaults under `"remote"`:

- `show_contact_remarks: false` (hides personal contact remarks)
- `max_lookback_days: 90` (clamps `since` and hides older history)
- `allow_sessions` / `deny_sessions` (denied sessions vanish from lists and searches)
- `allow_media: false` (blocks `get_media` unless explicitly enabled)
- `max_result_bytes: 16777216` and optional `max_text_chars`

Test remote policy locally before going live with `tg mcp stdio --remote-policy` or `tg mcp call <tool> '<json>' --remote-policy`.
