# Command Reference

## Global Options

Every `tg` command accepts these flags:

| Flag | Env Var | Description |
| --- | --- | --- |
| `--json` | `TG_JSON=1` | Emit structured JSON on stdout (for `query`, emits NDJSON rows like `--format json`) |
| `-h`, `--help` | | Print command help |
| `-V`, `--version` | | Print `tg <version>` (root command) |

## Source Options

All data-reading commands (`sessions`, `unread`, `members`, `doctor`, `messages`, `search`, `query`, `media`, `export`, `mcp stdio`, `mcp serve`, `mcp call`) share:

| Flag | Description |
| --- | --- |
| `--db-dir <dir>` | Path to encrypted `db_storage` directory (auto-detected if omitted; also honors `TG_DATA_DIR` on Windows) |
| `--keys <file>` | Path to `all_keys.json` (default: `$TG_HOME/all_keys.json` or `~/.tg/all_keys.json`) |
| `--jobs <n>` | Worker parallelism (`0` = automatic) |

## Subcommands

### `tg sessions [QUERY]` / `tg unread [QUERY]`

List all conversations or only conversations with unread messages, ordered by most recent activity.

- `--top <n>`: maximum sessions to display (default `30`).

### `tg messages SESSION` (shorthand: `tg SESSION`)

Read messages from one chat or official account.

- `--limit <n>`: row limit (defaults to `50` unless `--since` or `--all-time` is set).
- `--offset <n>`: skip `<n>` messages from the newest end (or oldest end with `--head`).
- `--since <time>`: inclusive start bound.
- `--all-time`: read the full local history (conflicts with `--since`).
- `--head` / `--tail`: chronological oldest-first (`--head`) vs latest window (`--tail`, default).
- `--search <text>`: substring filter within this chat.
- `--sender <who>`: `me`, stable account id, or exact displayed sender name.
- `--time-bucket <bucket>`: `1m` (`1min`), `1h`, `1d`, `1mo`, `1y`, `full`, or `none`.
- `--anonymous`: show public names instead of personal contact remarks.

### `tg search QUERY`

Fast global search via the client's upstream FTS5 database.

- `--limit <n>`: maximum hits (default `20`, must be `> 0`).
- `--since <time>`: inclusive start bound.
- `--anonymous`: show public names instead of personal contact remarks.

### `tg query`

Exhaustive structured scan across message shards. Requires at least one of `--session`, `--contains`, `--raw-contains`, `--has`, `--sender`, or `--since`.

- `--session <chat>`: restrict to one chat or official account.
- `--official`: include official-account shards (`biz_message_N.db`) when `--session` is omitted.
- `--contains <text>`: repeatable decoded-body keyword filter.
- `--not <text>`: repeatable excluded keyword filter.
- `--match-mode <all|any>`: how multiple `--contains` values combine (default `all`).
- `--raw-contains <text>`: repeatable substring filter on decompressed raw body (`raw_body`).
- `--has <type>`: repeatable media filter (`voice`, `image`, `sticker`, `file`, `video`).
- `--sender <who>`: `me`, account id, or exact displayed name.
- `--since <time>` / `--until <time>`: `[since, until)` time window (`--until` is exclusive).
- `--limit <n>` / `--offset <n>`: row pagination (default limit `100`).
- `--all-time`: stream every matching row unless `--limit` is also explicitly passed.
- `--order <newest|oldest>`: sort direction (default `newest`).
- `--fields <list>`: comma-separated columns from `time,session,sender,sender_id,type,body,raw_body,timestamp`.
- `--format <table|json>`: table or NDJSON lines (`--json` also selects NDJSON).
- `--max-cell-chars <n>`: cell truncation in `table` mode (default `500`).
- `--anonymous`: show public names instead of personal contact remarks.

### `tg members SESSION`

Inspect a group's current member roster from `contact.db`.

- `--inactive-since <time>`: list only members with no recorded messages since `<time>`.
- `--friends`: list only members with conservative local friendship flags (no shard scan; conflicts with `--inactive-since`).
- `--anonymous`: show public names instead of personal contact remarks.

### `tg media SESSION ID...`

Decrypt specific cached images or video covers (`32` lowercase hex chars or `[img:<id>]`).

- `--output <dir>`: target directory (default `$TMPDIR/tg-media`, mode `0700`, files `0600`).

### `tg export SESSION`

Write a complete chat archive (`chat.txt`, `chat.csv`, `chat.json`, and `media/`).

- `--output <dir>`: destination directory (default `exported`).

### `tg keys [auto|login|lldb-login]`

Derive or capture database encryption keys.

- `--method <auto|login|lldb-login>`: alternative to positional method.
- `--timeout <secs>`: capture timeout (`30` for `auto`, `180` for `login`).
- `--db-dir <dir>`: source `db_storage` override.
- `--output <file>`: destination `all_keys.json` path.
- `--jobs <n>`: PBKDF2 derivation parallelism.

### `tg doctor [SESSION]`

Run non-stopping health checks across the client process, built-in media/voice decoders, key store, source databases, WAL files, session DB, FTS DB, and optional chat resolution.

### `tg skills` (alias: `tg skill`)

Serve version-matched bundled agent skills.

- `tg skills` / `tg skills list`: list visible bundled skills.
- `tg skills get <name>... [--ref <ref>] [--full] [--all]`: print skill markdown or specific references.
- `tg skills path [name]`: print active skills source or default install path.
- `tg skills install [--dir <dir>] [--stub]`: install rendered local skill files (default `$CODEX_HOME/skills/tg` or `~/.codex/skills/tg`).

### `tg mcp`

- `tg mcp stdio [--remote-policy]`: run MCP server over stdin/stdout.
- `tg mcp call <tool> [<arguments-json> | -] [--remote-policy]`: run one MCP tool call directly from the CLI and print its JSON result.
- `tg mcp init`, `tg mcp serve`, `tg mcp status`, `tg mcp revoke`, `tg mcp audit`: configure and manage the OAuth-protected remote HTTP MCP server.

### `tg completions <fish|zsh|bash>`

Write static shell completion script to stdout.

## Environment Variables

| Variable | Effect |
| --- | --- |
| `TG_HOME` | Override state directory (default `~/.tg`) |
| `TG_DATA_DIR` | Additional Windows root directory to scan for `db_storage` |
| `TG_JSON` | Default `--json` when truthy (`1`, `true`, `yes`) |
| `TG_LOG` | Stderr log level: `error`, `warn`, `info` (default), `debug` |
| `TG_SKILLS_DIR` | Override bundled skills directory with a custom local directory |
| `TG_FFMPEG` | Optional external `ffmpeg` executable override (default uses built-in pure-Go HEVC decoder) |
| `TG_VOICE_DECODER` | Optional external voice decoder override (default uses built-in WASM WAV decoder) |

## Exit Codes

- `0`: success
- `1`: runtime error (missing keys, unknown chat, I/O error, tool `isError`)
- `2`: CLI usage / flag validation error
