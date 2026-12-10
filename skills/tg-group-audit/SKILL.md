---
name: tg-group-audit
description: Audit group rosters of The Chinese Green App, find locally confirmed friends in a group, or review inactive members with tg members. Use when the user asks who is in a group, who speaks most, who has been silent since a date, or which members of a group are already in their contacts.
allowed-tools: Bash(tg:*)
---

# tg group-audit workflow

`tg members` combines the current group roster in `contact.db` of The Chinese Green App desktop databases with speaking activity across all local message shards, or intersects the roster with conservative local friendship metadata.

## Workflow

1. **Resolve the exact group ID (`...@chatroom`)**:

```bash
tg sessions "Product Team"
```

2. **Always pass `--anonymous`** on group commands unless the user explicitly asks for their private contact remarks:

```bash
# Full current roster ranked by speaking activity
tg members 123456789@chatroom --anonymous

# Members who are already confirmed local friends (fast; does not scan message shards)
tg members 123456789@chatroom --friends --anonymous

# Review members with no locally recorded messages in the last 180 days / 1 year
tg members 123456789@chatroom --inactive-since 180d --anonymous
tg members 123456789@chatroom --inactive-since 2025-06-01 --anonymous --json
```

Note: relative durations use `min`, `h`, `d`, `w`, `y`, `today`, `yesterday`. `--friends` cannot be combined with `--inactive-since`.

## Mandatory interpretation boundaries

Always communicate these boundaries when reporting `tg members` output:

1. **No join timestamps**: local group rosters do not record when someone joined. A person who joined yesterday has `0` messages over the past year; always remind the user to review recent joiners before removing anyone.
2. **Local history horizon**: check the `Local sender history: <start> to <end>` header (or `Warning: local sender history does not reach the cutoff`). If this device's history starts after `--inactive-since`, silence before `<start>` cannot be proven.
3. **Conservative `--friends` check**: `--friends` uses strict local contact relationship flags and excludes ambiguous, deleted, stranger, or service entries. It is neither exhaustive nor a live reciprocal-friendship check.
4. **Read-only**: `tg` never modifies groups or removes members.
