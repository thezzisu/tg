---
name: export
description: Complete chat and media archive workflow with tg export and tg media. Use when the user asks to back up a Telegram conversation or group to txt/csv/json, save all locally cached photos, videos, stickers, files, or decode voice messages to WAV.
allowed-tools: Bash(tg:*)
---

# tg export workflow

`tg export` archives an entire chat or official account into `chat.txt`, `chat.csv`, `chat.json`, and a `media/` folder containing every locally cached attachment. All decoding—including `tggf` HEVC images/stickers to JPEG and native voice messages to 24 kHz WAV—is built directly into `tg` with no external dependencies.

## Workflow

1. **Resolve the exact session ID** so fuzzy matching never exports the wrong conversation:

```bash
tg sessions "联系人或群名"
```

2. **Choose a clean output directory** and run the export:

```bash
tg export tgid_xxx --output exported/contact-backup
tg export 123456789@chatroom --output exported/group-backup --json
```

3. **Verify the output summary**:
   - `chat.txt`: human-readable chronological transcript (`[YYYY-MM-DD HH:MM:SS] Sender: Content`)
   - `chat.csv`: UTF-8 with BOM (`时间,发送者,类型,内容`) ready for Excel/Numbers
   - `chat.json`: full structured array (`time`, `timestamp`, `sender`, `type`, `type_name`, `content`)
   - `media/`:
     - Images and videos: `<32-hex-id>.<ext>`, matching `[img:<id>]` and video placeholders in `chat.txt`
     - Stickers: `<session>_Sticker_47_<NNNN>.<ext>` (AES-CBC decrypted; `tggf` HEVC converted to `.jpg`)
     - Files: `<session>_File_<type>_<NNNN>.<ext>`
     - Voices: `<session>_Voice_34_<NNNN>_<local_id>.wav` (24 kHz 16-bit mono WAV, or `.amr` / `.voice` fallback if corrupt)

## Caveats to surface to the user

- **Local cache only**: `tg` never downloads missing media from remote servers. If high-resolution photos, videos, or files were never opened on this computer (or were cleaned by storage management), ask the user to open/download them in Telegram first and re-run `tg export`.
- **Sensitive output**: the exported directory contains unencrypted chat text and decrypted media files. Store or transfer it securely.
- **Single-image inspection**: if you only need to view 1–5 images mentioned in a transcript, use `tg media <session> <id>...` instead of `tg export`.
