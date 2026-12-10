---
name: tg
description: Local Telegram chat history CLI for AI agents. Use when the user wants to read, search, filter, summarize, audit group members, view cached images, export, or troubleshoot local macOS, Linux, or Windows Telegram chat history. Triggers include requests mentioning Telegram聊天记录, Telegram聊天, Telegram群, Telegram里, "read messages with someone", "search chat history", "find what a group discussed", "check unread chats", "audit inactive group members", "export chat history", or troubleshooting why local chat history cannot be read. Prefer tg over ad-hoc database scripts so chat data stays read-only and local.
allowed-tools: Bash(tg:*)
hidden: true
---

# tg

Fast, self-contained local Telegram chat history CLI for AI agents on macOS, Linux, and Windows. Uses an embedded SQLCipher engine, pure-Go HEVC image decoding, and an embedded voice WAV decoder with zero external runtime tool dependencies.

Install: `brew install xiaotianxt/tap/tg` (or download the standalone `tg.exe` release on Windows)

## Start here

This file is a discovery stub, not the full usage guide. Before running `tg` data commands, load the workflow guide that matches the installed CLI version:

```bash
tg skills get core             # start here: privacy rules, the core loop, common tasks, troubleshooting
```

The core guide ends with a routing table of focused references (`commands`, `setup-and-keys`, `query-and-export`, `mcp-server`, `privacy-and-safety`). Load one reference with `tg skills get core --ref <name>`, or use `tg skills get core --full` only when you need every reference at once.

The CLI serves skill content compiled into the installed binary, so instructions never drift from the installed `tg` version.

## Specialized skills

Load a specialized skill when the task focuses on archiving, group roster analysis, or MCP integration:

```bash
tg skills get export           # Full chat + cached media/voice WAV archiving workflow
tg skills get group-audit      # Group member rosters, confirmed local friends, and inactivity review
tg skills get mcp-setup        # Local stdio MCP, `tg mcp call`, and remote OAuth MCP server setup
```

Run `tg skills list` to see every skill available in the installed version.
