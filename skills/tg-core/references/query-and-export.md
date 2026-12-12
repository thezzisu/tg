# Structured Query, Media, and Export

## Choosing Between `messages` and `query`

| Goal | Best Command | Why |
| --- | --- | --- |
| Read chronological conversation in one chat | `tg messages <chat>` | Groups messages by time bucket, supports `--since` / `--until` date slices and `--limit` / `--offset` / `--head`, shows local history start note |
| Keyword / multi-keyword / exclusion search (one or all chats) | `tg query --contains ...` | Case-insensitive substring match over decoded text across every message type, with `--offset` / `--all-time` pagination |
| Verify context around a `query` hit or nested forward | `tg messages <session_id> --since ... --until ...` | Pull `session_id` and `time` from `tg query --fields time,session_id,sender,body`, then read the surrounding chat window |
| Filter by sender across one or all chats | `tg query --sender ...` (or `messages --sender`) | Resolves `me` (`Me`), stable `sender_id`, or exact display name |
| Filter by attachment type (`voice`, `image`, `sticker`, `file`, `video`) | `tg query --has <type>` | Matches decoded structured media classifications (including forwarded records) |
| Search payment receipts or subscription articles | `tg query --official ...` | Includes `biz_message_N.db` official-account shards |

## Advanced `tg query` Patterns

Stream complete machine-readable NDJSON to a file or jq pipeline with flat memory usage:

```bash
tg query --session "Product Team" --all-time --json --fields timestamp,sender,sender_id,type,body --anonymous > group.jsonl
```

Count messages per person reliably across display-name changes by grouping on `sender_id`:

```bash
tg query --session "Product Team" --since 30d --all-time --json --fields sender_id,sender --anonymous
```

Inspect raw decompressed XML/app-message payloads when debugging message schemas:

```bash
tg query --raw-contains "<appmsg" --fields time,session,type,raw_body --limit 10 --anonymous
```

## Viewing Media (`tg media`)

Transcripts render images as `[img:<32-hex-id>]`, stickers as `[sticker:<32-hex-id>]`, top-level videos as `[video WxH <32-hex-id>]`, and forwarded videos as `[video MmSSs <fullmd5> cover:<thumbfullmd5>]`.

```bash
tg media "Alice" e7c6bdd4fe5f994cd379e443ebc402b6
tg media "Product Team" "[img:e7c6bdd4fe5f994cd379e443ebc402b6]" --json
```

- Prefers `original` (`_h.dat`), then `standard` (`.dat`), then `thumbnail` (`_t.dat`), plus cached stickers, video covers, and MP4 videos.
- Decrypts V2 `.dat` encryption using keys derived from `kvcomm` statistics and converts `wxgf` HEVC pictures to JPEG in pure Go.
- Writes decrypted files only to `$TMPDIR/tg-media` (or `--output DIR`) with private permissions (`0700` directory, `0600` files).

## Full Archive (`tg export`)

```bash
tg export "Alice" --output exported/alice
tg export "Product Team" --output exported/product --json
```

Produces:

- `chat.txt`: human-readable chronological log (`Chat History: <Display Name> (<username>)`)
- `chat.csv`: UTF-8 with BOM (`Time,Sender,Type,Content`) for spreadsheet tools
- `chat.json`: structured message array
- `media/`:
  - Images and videos named `<id>.<ext>` matching `[img:<id>]` / `[video ... <id>]` tags in `chat.txt`
  - Stickers decrypted and converted from `wxgf` HEVC to `.jpg` in pure Go
  - Files exported under `<chat>_File_<type>_<index>.<ext>`
  - Voice messages decoded in-memory to 24 kHz 16-bit mono `.wav` via the built-in SILK v3 WASM decoder (falling back to `.silk` only if a raw frame is corrupt; AMR voices save as `.amr`)
