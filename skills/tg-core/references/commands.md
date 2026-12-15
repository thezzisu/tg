# Command Reference

## Global Options

Every `tg` command accepts these flags:

| Flag | Env Var | Description |
| --- | --- | --- |
| `--json` | `TG_JSON=1` | Emit structured JSON on stdout (for `query`, emits NDJSON rows) |
| `-h`, `--help` | | Print command help |
| `-V`, `--version` | | Print `tg <version>` (root command) |

## Source Options

All data-reading commands (`sessions`, `unread`, `members`, `doctor`, `messages`, `query`, `media`, `export`) share:

| Flag | Description |
| --- | --- |
| `--db-dir <dir>` | Path to encrypted `db_storage` directory (auto-detected if omitted; also honors `TG_DATA_DIR` on Windows) |
| `--state-db <file>` | Path to `state.db` SQLite state store (default: `$TG_STATE_DB`, `$XDG_DATA_HOME/tg/state.db` or `~/.local/share/tg/state.db` on Unix, `%LOCALAPPDATA%\tg\state.db` on Windows) |
| `--jobs <n>` | Worker parallelism (`0` = automatic) |

## Subcommands

### `tg sessions [QUERY]` / `tg unread [QUERY]`

List all conversations or only conversations with unread messages, ordered by most recent activity.

- `--top <n>`: maximum sessions to display (default `30`).

### `tg messages SESSION`

Read chronological messages from one chat or official account.

- `--limit <n>`: row limit (`> 0`; defaults to `50` unless `--since` or `--all-time` is set).
- `--offset <n>`: skip `<n>` messages from the newest end (or oldest end with `--head`).
- `--since <time>` / `--until <time>`: `[since, until)` time window (`--until` is exclusive).
- `--all-time`: read the full local history (conflicts with `--since`).
- `--head`: chronological oldest-first window instead of the default latest window.
- `--sender <who>`: `me` (`Me`), stable account id, or exact displayed sender name.
- `--time-bucket <bucket>`: `1m` (`1min`), `1h`, `1d`, `1mo`, `1y`, `full`, or `none`.
- `--anonymous`: show public names instead of personal contact remarks.

### `tg query`

Search and filter across message shards. Requires at least one of `--session`, `--contains`, `--raw-contains`, `--has`, `--sender`, or `--since`.

- `--session <chat>`: restrict to one chat or official account.
- `--official`: include official-account shards (`biz_message_N.db`) when `--session` is omitted.
- `--contains <text>`: repeatable case-insensitive decoded-body keyword filter.
- `--not <text>`: repeatable case-insensitive excluded keyword filter.
- `--match-mode <all|any>`: how multiple `--contains` values combine (default `all`).
- `--raw-contains <text>`: repeatable substring filter on decompressed raw body (`raw_body`).
- `--has <type>`: repeatable media filter (`voice`, `image`, `sticker`, `file`, `video`).
- `--sender <who>`: `me` (`Me`), account id, or exact displayed name.
- `--since <time>` / `--until <time>`: `[since, until)` time window (`--until` is exclusive).
- `--limit <n>` / `--offset <n>`: row pagination (default limit `100`, must be `> 0`).
- `--all-time`: stream every matching row unless `--limit` is also explicitly passed.
- `--order <newest|oldest>`: sort direction (default `newest`).
- `--fields <list>`: comma-separated columns from `time,session,session_id,sender,sender_id,type,body,raw_body,timestamp`.
- `--max-cell-chars <n>`: cell truncation in table mode (default `500`; `--json` emits untruncated NDJSON).
- `--anonymous`: show public names instead of personal contact remarks.

### `tg members SESSION`

Inspect a group's current member roster from `contact.db`.

- `--inactive-since <time>`: list only members with no recorded messages since `<time>`.
- `--friends`: list only members with conservative local friendship flags (no shard scan; conflicts with `--inactive-since`).
- `--anonymous`: show public names instead of personal contact remarks.

### `tg media SESSION ID...`

Decrypt specific cached images, stickers, video covers, or videos (`32` lowercase hex chars, `cover:<id>`, `[img:<id>]`, `[sticker:<id>]`, or `[video ... <id>]`).

- `--output <dir>`: target directory (default `$TMPDIR/tg-media`, mode `0700`, files `0600`).

### `tg export SESSION`

Write a complete chat archive (`chat.txt`, `chat.csv`, `chat.json`, and `media/`).

- `--output <dir>`: destination directory (default `exported`).

### `tg keys [auto|login|lldb-login]`

Derive or capture database encryption keys into `state.db`. Always run as your normal user (never prefix `tg` with `sudo`).

- `--timeout <secs>`: capture timeout (`30` for `auto`, `180` for `login`).
- `--db-dir <dir>`: source `db_storage` override.
- `--state-db <file>`: destination `state.db` path.
- `--jobs <n>`: PBKDF2 derivation parallelism.

### `tg doctor [SESSION]`

Run non-stopping health checks across the desktop client process, built-in media/voice decoders, `state.db` key store, source databases, WAL files, session DB, and optional chat resolution.

### `tg skills`

Serve version-matched bundled agent skills directly from the embedded `skills/` filesystem.

- `tg skills` / `tg skills list`: list bundled skills (`core`, `export`, `group-audit`).
- `tg skills get <name>... [--ref <ref>] [--full] [--all]`: print skill markdown or specific references.
- `tg skills path [name]`: print active skills source or path for a skill.

### `tg update`

Update `tg` in place from GitHub Releases (verifies SHA-256 against `checksums.txt` before replacing the binary).

- `--check`: check whether a newer release is available without modifying the binary.
- `--version <tag>`: install a specific release version (e.g. `v2.0.8`).
- `--force`: reinstall even when the current version already matches.

### `tg completions <fish|zsh|bash|powershell>`

Write shell completion script to stdout.

## Environment Variables

| Variable | Effect |
| --- | --- |
| `TG_STATE_DB` | Override `state.db` path (default: `$XDG_DATA_HOME/tg/state.db` or `~/.local/share/tg/state.db` on Unix, `%LOCALAPPDATA%\tg\state.db` on Windows) |
| `TG_DATA_DIR` | Additional Windows root directory to scan for `db_storage` |
| `TG_JSON` | Default `--json` when truthy (`1`, `true`, `yes`) |
| `TG_LOG` | Stderr log level: `error`, `warn`, `info` (default), `debug` |
| `TG_SKILLS_DIR` | Override bundled skills directory with a custom local directory |
| `TG_FFMPEG` | Optional external `ffmpeg` executable override (default uses built-in pure-Go HEVC decoder) |
| `TG_VOICE_DECODER` | Optional external voice decoder override (default uses built-in SILK v3 WASM WAV decoder) |

## Exit Codes

- `0`: success
- `1`: runtime error (missing keys, unknown chat, I/O error)
- `2`: CLI usage / flag validation error
