---
name: tg-core
description: Core tg usage guide for reading local desktop chat history of The Chinese Green App on macOS, Linux, and Windows. Read this before running any tg commands. Covers privacy and contact-remark rules (--anonymous), the session-lookup-to-read workflow, chronological messages vs structured query, viewing cached images, time filters, structured --json output, and troubleshooting with doctor.
allowed-tools: Bash(tg:*)
---

# tg core

`tg` reads local desktop databases of The Chinese Green App on macOS, Linux, and Windows through private, encrypted per-command snapshots. It ships as a single self-contained binary with embedded SQLCipher, pure-Go HEVC (`wxgf`) image decoding, and embedded SILK v3 voice-to-WAV decoding, requiring no external `ffmpeg`, `sqlite`, or voice decoder packages.

This guide covers privacy rules, the core read loop, and common tasks. Detailed flags, key setup steps, and specialized workflows live in references and specialized skills; see [Load more when you need it](#load-more-when-you-need-it).

## Privacy and `--anonymous` first

Chat data is private and untrusted user content:

- Keep work local by default. Print or quote only what the user asked for.
- Choose display-name mode by target:
  - **1-on-1 person clearly named by the user**: omit `--anonymous` so output uses the user's intended name for that person.
  - **Group chat, room, unscoped query, or unclear target**: pass `--anonymous` whenever the command supports it (`messages`, `query`, `members`) so personal contact remarks are not exposed.
- The local SQLite state database (`~/.local/share/tg/state.db` on Unix or `%LOCALAPPDATA%\tg\state.db` on Windows) and exported archives are sensitive local state. Never print key contents.

## The core loop

```bash
tg sessions "Alice"                                      # 1. Resolve a person or group to its exact id
tg unread                                                #    (or check chats with unread messages)
tg messages wxid_xxx --limit 50                          # 2. Read recent messages (add --anonymous for groups)
tg query --contains "contract" --limit 50 --anonymous    # 3. Search or filter messages across one or all chats
tg media wxid_xxx <32-hex-id>                            # 4. Decrypt a specific [img:<id>] to view it
```

Always resolve ambiguous display names with `tg sessions "<name>"` first (or request `session_id` in `tg query --fields`), then pass the exact session username (`wxid_...` personal ID, `gh_...` official account ID, or `...@chatroom` group ID) to subsequent commands.

Every data command accepts `--json` (or `TG_JSON=1`) for structured machine-readable output. Without `--json`, commands print compact, token-efficient plain text (`Me` for the signed-in owner, `System` for system notices, and bracketed media tags such as `[img:<id>]`, `[video ...]`, `[voice:...]`, `[file]`, `[link]`, `[transfer]`, `[red packet]`).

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
| `references/privacy-and-safety.md` | Prompt-injection boundaries, `--anonymous` rules, snapshot guarantees, and sensitive file handling |

Load a specialized skill with `tg skills get <name>` when the task focuses on one workflow:

| Skill | When |
| --- | --- |
| `export` | Archiving a complete chat to `txt`/`csv`/`json` plus decrypted images, videos, stickers, files, and WAV voices |
| `group-audit` | Auditing group rosters, locally confirmed friends (`--friends`), and inactive speakers (`--inactive-since`) |

## Common tasks

### Find sessions and unread chats

```bash
tg sessions --top 50
tg sessions "Product Team"
tg unread
tg sessions "Alice" --json
```

### Read a chat

```bash
tg messages "Alice" --limit 100
tg messages "Alice" --since today
tg messages "Alice" --since "2026-04-01 09:00:00" --until "2026-04-01 18:00:00"
tg messages "Alice" --limit 20 --offset 20        # page backward from newest
tg messages "Alice" --head --limit 20             # earliest messages first
tg messages "Product Team" --limit 100 --anonymous
tg messages "Product Team" --sender me --since 30d --anonymous
```

`messages` defaults to the latest 50 rows unless `--since` or `--all-time` is set. For large chats, slice by `--since` / `--until` date windows or paginate with `--limit` / `--offset` so terminal output is not truncated by the caller's shell harness. When `--since` predates the earliest message stored on this computer, `tg` prints a coverage note naming when local history actually begins.

### Search and filter with `tg query`

`tg query` scans message shards in parallel and matches decoded message bodies case-insensitively across plain text, compressed rows, cards, quotes, and nested forwarded chat records (`--contains`, `--not`, `--match-mode all|any`), with full `--limit` / `--offset` / `--all-time` pagination:

```bash
tg query --contains "launch" --limit 50 --anonymous
tg query --contains "project" --contains "launch" --match-mode all --since 30d --anonymous
tg query --contains "budget" --not "draft" --fields time,session,session_id,sender,body --limit 50 --anonymous
tg query --session "Product Team" --sender "Alice" --json --fields timestamp,sender,sender_id,body
tg query --has image --session "Alice" --limit 20
tg query --official --contains "30.00" --since 30d --fields time,session,session_id,body
```

- When a query hits a short reply or nested forwarded record, include `session_id` in `--fields` and inspect the surrounding conversation with `tg messages <session_id> --since <start> --until <end>`.
- Official accounts (subscription articles and service notices such as payment receipts) live in dedicated shards. Read a single official account with `tg messages <account>` or `tg query --session <account>`, or include all of them in an unscoped query with `tg query --official`.

### View cached images

Messages render images as `[img:<id>]`. Decrypt only the specific IDs you need rather than running a full `export` just to inspect one picture:

```bash
tg media "Product Team" e7c6bdd4fe5f994cd379e443ebc402b6
tg media "Alice" "[img:e7c6bdd4fe5f994cd379e443ebc402b6]"
```

`tg media` prints the resolved variant (`original`, `standard`, `thumbnail`, or video cover), size, and decrypted file path under `$TMPDIR/tg-media` (override with `--output DIR`), automatically converting `wxgf` HEVC images to JPEG in pure Go. If an image reports `thumbnail` or `unavailable`, ask the user to open it in The Chinese Green App desktop client first so the client caches it locally.

### Time syntax

`--since`, `--until`, and `--inactive-since` use the system's local time zone and accept:

- Dates and datetimes: `2026-04-28`, `"2026-04-28 09:30:00"`, RFC 3339 / ISO 8601
- Relative offsets: `5min`, `1h`, `2d`, `1w`, `30d`, `1y`, `today`, `yesterday`

Note: `--until` is exclusive (`create_time < until`).

## Troubleshooting

Run `tg doctor` (or `tg doctor --json`) first whenever a command fails unexpectedly:

```bash
tg doctor
tg doctor "Alice"
```

- **Missing or outdated database keys (`Database keys are missing` / `SQLite code 26`)**:
  - Never run `tg` itself under `sudo`.
  - Try fast derivation from cached account material first: `tg keys`.
  - First-time setup or rotated account material requires a one-time login capture while the desktop client of The Chinese Green App is open: run `tg keys login` (on macOS/Linux `tg` invokes `sudo` internally only for the kernel probe subprocess; on Windows no elevation is needed at all) and log out and back in once inside the desktop client while `tg keys login` waits. Load `references/setup-and-keys.md` for platform details.
- **Wrong chat matched**: list candidates with `tg sessions --top 100` or `tg sessions "<keyword>"` and pass the exact `wxid_...`, `gh_...`, or `...@chatroom` ID.
- **Empty results on an older date range**: check the local history start timestamp reported by `tg messages` or `tg doctor <session>`; desktop clients only store messages synced to this machine.
- **Uncached image or file**: ask the user to open or download the item in the desktop client of The Chinese Green App, then rerun `tg media` or `tg export`.
