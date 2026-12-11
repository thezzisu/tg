---
name: tg-export
description: Complete chat and media archive workflow with tg export and tg media for The Chinese Green App. Use when the user asks to back up a conversation or group from The Chinese Green App desktop client to txt/csv/json, save all locally cached photos, videos, stickers, files, or decode voice messages to WAV.
allowed-tools: Bash(tg:*)
---

# tg export workflow

`tg export` archives an entire chat or official account from The Chinese Green App desktop databases into `chat.txt`, `chat.csv`, `chat.json`, and a `media/` folder containing every locally cached attachment. All decoding, including `wxgf` HEVC images/stickers to JPEG and SILK v3 voice messages to 24 kHz WAV, is built directly into `tg` with no external dependencies.

## Workflow

1. **Resolve the exact session ID** so fuzzy matching never exports the wrong conversation:

```bash
tg sessions "Alice"
```

2. **Choose a clean output directory** and run the export:

```bash
tg export wxid_xxx --output exported/contact-backup
tg export 123456789@chatroom --output exported/group-backup --json
```

3. **Verify the output summary**:
   - `chat.txt`: human-readable chronological transcript (`[YYYY-MM-DD HH:MM:SS] Sender: Content`)
   - `chat.csv`: UTF-8 with BOM (`Time,Sender,Type,Content`) ready for Excel/Numbers
   - `chat.json`: full structured array (`time`, `timestamp`, `sender`, `type`, `type_name`, `content`)
   - `media/`:
     - Images and videos: `<32-hex-id>.<ext>`, matching `[img:<id>]`, `[video WxH <id>]`, and forwarded `[video MmSSs <fullmd5> cover:<thumbfullmd5>]` placeholders in `chat.txt`
     - Stickers: `<session>_Sticker_47_<NNNN>.<ext>` (AES-CBC decrypted; `wxgf` HEVC converted to `.jpg`)
     - Files: `<session>_File_<type>_<NNNN>.<ext>`
     - Voices: `<session>_Voice_34_<NNNN>_<local_id>.wav` (24 kHz 16-bit mono WAV, or `.amr` / `.silk` fallback if corrupt)

## Caveats to surface to the user

- **Local cache only**: `tg` never downloads missing media from remote servers. If high-resolution photos, videos, or files were never opened on this computer (or were cleaned by storage management), ask the user to open or download them in the desktop client of The Chinese Green App first and rerun `tg export`.
- **Sensitive output**: the exported directory contains unencrypted chat text and decrypted media files. Store or transfer it securely.
- **Single-image inspection**: if you only need to view 1-5 images mentioned in a transcript, use `tg media <session> <id>...` instead of `tg export`.
