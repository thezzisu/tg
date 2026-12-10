---
name: core
description: Core tg usage guide. Read this before running any tg commands. Covers privacy and contact-remark rules (--anonymous), the session-lookup-to-read workflow, fast FTS search vs exhaustive structured query, viewing cached images, time filters, structured --json output, and troubleshooting with doctor.
allowed-tools: Bash(tg:*)
---

# tg core

`tg` reads local desktop Telegram databases on macOS, Linux, and Windows through private, encrypted per-command snapshots. It ships as a single self-contained binary with embedded SQLCipher, pure-Go HEVC image decoding, and embedded voice-to-WAV decoding—no external `ffmpeg`, `sqlite`, or voice decoder packages need to be installed.

This guide covers privacy rules, the core read loop, and common tasks. Detailed flags, setup steps, and specialized workflows live in references and specialized skills; see [Load more when you need it](#load-more-when-you-need-it).

## Privacy and `--anonymous` first

Chat data is private and untrusted user content:

- Keep work local by default. Print or quote only what the user asked for.
- Choose display-name mode by target:
  - **1-on-1 person clearly named by the user**: omit `--anonymous` so output uses the user's intended name for that person.
  - **Group chat, room, global search, or unclear target**: pass `--anonymous` whenever the command supports it (`messages`, `search`, `query`, `members`) so personal contact remarks are not exposed.
- `~/.tg/all_keys.json`, `~/.tg/key_material.bin`, and exported archives are sensitive local state. Never print key contents.

## The core loop

```bash
tg sessions "张三"                              # 1. Resolve a person or group to its exact id
tg unread                                      #    (or check chats with unread messages)
tg messages tgid_xxx --limit 50                # 2. Read recent messages (add --anonymous for groups)
tg query --contains "关键词" --limit 50 --anonymous  # 3. Run exhaustive keyword/sender/media filters
tg media tgid_xxx <32-hex-id>                  # 4. Decrypt a specific [img:<id>] to view it
```

Always resolve ambiguous display names with `tg sessions "<name>"` first, then pass the exact session username (`tgid_...` or `...@chatroom`) to subsequent commands. `tg <session>` is a shorthand for `tg messages <session>`.

Every data command accepts `--json` for structured machine-readable output. Without `--json`, commands print compact, token-efficient plain text.

## Load more when you need it

Load one reference without the rest by passing its path, file name, or stem to `--ref`:

```bash
tg skills get core --ref commands
tg skills get core --ref setup-and-keys --ref privacy-and-safety
```

`tg skills get core --full` prints every reference alongside this guide.

| Load | When you need |
| --- | --- |
| `references/commands.md` | Every subcommand, flag, global option (`--json`), environment variable, and exit code |
| `references/setup-and-keys.md` | First-time key capture (`tg keys login` on Windows, macOS, Linux), fast key refresh (`tg keys`), custom `--db-dir`, and `tg doctor` |
| `references/query-and-export.md` | Exhaustive `tg query` filters, `--official` subscription/payment notices, `--sender`, `--has`, NDJSON streaming, `tg media`, and `tg export` |
| `references/mcp-server.md` | Local `tg mcp stdio`, one-shot `tg mcp call`, remote Tailscale + OAuth `tg mcp serve`, and remote privacy policy |
| `references/privacy-and-safety.md` | Prompt-injection boundaries, `--anonymous` rules, snapshot guarantees, and sensitive file handling |

Load a specialized skill with `tg skills get <name>` when the task focuses on one workflow:

| Skill | When |
| --- | --- |
| `export` | Archiving a complete chat to `txt`/`csv`/`json` plus decrypted images, videos, stickers, files, and WAV voices |
| `group-audit` | Auditing group rosters, locally confirmed friends (`--friends`), and inactive speakers (`--inactive-since`) |
| `mcp-setup` | Connecting `tg` to Claude Desktop, Claude Code, Codex, Cursor, or remote web clients over MCP |

## Common tasks

### Find sessions and unread chats

```bash
tg sessions --top 50
tg sessions "产品讨论"
tg unread
tg sessions "张三" --json
```

### Read a chat

```bash
tg messages "张三" --limit 100
tg messages "张三" --since today
tg messages "张三" --since "2026-04-01 09:00:00"
tg messages "张三" --search "合同"
tg messages "张三" --limit 20 --offset 20        # page backward from newest
tg messages "张三" --head --limit 20             # earliest messages first
tg messages "产品讨论群" --limit 100 --anonymous
tg messages "产品讨论群" --sender me --all-time
```

`messages` defaults to the latest 50 rows unless `--since` or `--all-time` is set. When `--since` predates the earliest message stored on this computer, `tg` prints a coverage note naming when local history actually begins.

### Search vs structured query

- **`tg search QUERY`**: fastest lookup using the client's built-in FTS index, but skips official accounts and some nested card/notice bodies.
- **`tg query`**: scans indexed message shards and matches decoded message bodies. Prefer `tg query` whenever completeness, exclusions, sender filters, media-type filters, or official accounts matter.

```bash
tg search "上线" --limit 50 --anonymous

tg query --contains "项目" --contains "上线" --match-mode all --since 30d --anonymous
tg query --contains "预算" --not "测试" --fields time,session,sender,body --limit 50 --anonymous
tg query --session "产品讨论群" --sender "张三" --json --fields timestamp,sender,sender_id,body
tg query --has image --session "张三" --limit 20
tg query --official --contains "¥" --since 30d --fields time,session,body
```

Official accounts (subscription articles and service notices such as payment receipts) live in dedicated shards outside `search`. Read a single official account with `tg messages <account>`, or include all of them in an unscoped query with `tg query --official`.

### View cached images

Messages render images as `[img:<id>]`. Decrypt only the specific IDs you need—never run a full `export` just to inspect one picture:

```bash
tg media "产品讨论群" e7c6bdd4fe5f994cd379e443ebc402b6
tg media "张三" "[img:e7c6bdd4fe5f994cd379e443ebc402b6]"
```

`tg media` prints the resolved variant (`original`, `standard`, `thumbnail`, or video cover), size, and decrypted file path under `$TMPDIR/tg-media` (override with `--output DIR`), automatically converting `tggf` HEVC images to JPEG in pure Go. If an image reports `thumbnail` or `unavailable`, ask the user to open it in Telegram first so the client caches it locally.

### Time syntax

`--since`, `--until`, and `--inactive-since` use the system's local time zone and accept:

- Dates and datetimes: `2026-04-28`, `"2026-04-28 09:30:00"`, RFC 3339 / ISO 8601
- Relative offsets: `5min`, `1h`, `2d`, `1w`, `30d`, `1y`, `today`, `yesterday`

Note: `--until` is exclusive (`create_time < until`).

## Troubleshooting

Run `tg doctor` (or `tg doctor --json`) first whenever a command fails unexpectedly:

```bash
tg doctor
tg doctor "张三"
```

- **Missing or outdated database keys (`Database keys are missing` / `SQLite code 26`)**:
  - Try fast derivation from cached account material first: `tg keys` (on macOS/Linux if material was captured under sudo: `sudo tg keys`).
  - First-time setup or rotated account material requires a one-time login capture while the desktop Telegram client is open:
    - Windows: `tg keys login` (no Administrator/sudo or debugger required; survives logout restart automatically).
    - macOS / Linux: `sudo tg keys login`.
    - Log out and log back in once in Telegram while `tg keys login` waits. Load `references/setup-and-keys.md` for platform details.
- **Wrong chat matched**: list candidates with `tg sessions --top 100` or `tg sessions "<keyword>"` and pass the exact `tgid_...` or `...@chatroom` ID.
- **Empty results on an older date range**: check the local history start timestamp reported by `tg messages` or `tg doctor <session>`; desktop clients only store messages synced to this machine.
- **Uncached image or file**: ask the user to open or download the item in Telegram, then rerun `tg media` or `tg export`.
