# First Setup and Key Management

`tg` never modifies or attaches SQLite directly to live databases, and it never stores a persistent decrypted database cache. Instead, it stores derived per-database keys and cached 32-byte account material in a private local SQLite state database (`state.db`, mode `0600`):

- **Linux & macOS**: `$XDG_DATA_HOME/tg/state.db` (defaults to `~/.local/share/tg/state.db`)
- **Windows**: `%LOCALAPPDATA%\tg\state.db`
- **Override**: `--state-db <path>` or `TG_STATE_DB=<path>`

Never run `tg` itself with `sudo`; `tg` always runs as your normal user so `state.db` and temporary directories stay owned by your user account.

## Fast Path (`tg keys`)

Whenever account material is already cached in `state.db` (for example after a new message shard is created):

```bash
tg keys
```

`tg keys` verifies existing keys against page 1 of each database and runs PBKDF2 only for new salts. No client restart or relogin is needed.

## One-Time Login Capture (`tg keys login`)

On a fresh setup, make sure the desktop client of The Chinese Green App is open and signed in, run `tg keys login` as your normal user, and then **log out and log back in once** inside the desktop client while the command waits (default timeout: 180 seconds):

```bash
tg keys login
```

### Windows (`x86_64`)

- No Administrator privileges and no external debugger are required.
- `tg` locates the current user's running desktop client and loaded database engine DLL, verifies the hook code fingerprint read-only, and sets a `DR0` CPU hardware execution breakpoint without patching client memory.
- Logging out on Windows exits the current client process. **That exit is normal**: `tg keys login` keeps waiting for the remainder of the timeout and automatically re-arms on the replacement process.
- Storage discovery checks custom paths recorded under `%APPDATA%` as well as `Documents`. For non-standard locations, set `$env:TG_DATA_DIR = 'D:\ChatData'` or pass `--db-dir`.

### macOS (`arm64`)

- Run `tg keys login` directly (do not prefix `tg` with `sudo`); `tg` authenticates `sudo` internally only for the `codesign` and `dtrace` subprocesses, relaunches the app natively in your user GUI session when re-signing a running app, and attaches an in-kernel `dtrace` probe that does not pause the UI.
- Fallback when `dtrace` is restricted in the environment: install Apple Command Line Tools, run `sudo DevToolsSecurity -enable` once, prepare/reopen the app, and run `tg keys lldb-login`.

### Linux (`x86_64` / `arm64`)

- Run `tg keys login` directly (do not prefix `tg` with `sudo`); `tg` invokes `sudo` internally only for the short-lived kernel `uprobe` helper via `tracefs` (`/sys/kernel/tracing` or `/sys/kernel/debug/tracing`) with `CONFIG_UPROBE_EVENTS`. No `gdb`, `lldb`, or `bpftrace` is required.
- If `tracefs` is unmounted, mount it first: `sudo mount -t tracefs tracefs /sys/kernel/tracing`.
- All probe events and trace instances are cleaned up automatically on exit, timeout, or Ctrl-C.

## Verifying Setup (`tg doctor`)

After capturing keys, verify everything in one pass:

```bash
tg doctor
tg doctor --json
tg doctor "Alice"
```

`tg doctor` checks:

1. Desktop client process status
2. Built-in HEVC image decoder (`OK (built-in)`) and built-in voice WAV decoder (`OK (built-in)`)
3. Usable keys count in `state.db`
4. Source `db_storage` directory, numbered chat shards, official-account shards, key coverage (`N/N message dbs`), and live WAL count
5. Read-only snapshot open of `session.db` and `message_fts.db`
6. Optional chat resolution, message table name, and row count across shards
