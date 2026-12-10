# First Setup and Key Management

`tg` never modifies or attaches SQLite directly to live databases, and it never stores a persistent decrypted database cache. Instead, it stores derived per-database keys in `~/.tg/all_keys.json` (`0600`) and cached account material in `~/.tg/key_material.bin` (`0600`).

## Fast Path (`tg keys`)

Whenever `key_material.bin` already exists on the machine (for example after a new message shard is created):

```bash
tg keys
```

(On macOS or Linux, if `key_material.bin` was created under `sudo`, run `sudo tg keys`.)

`tg keys` verifies existing keys against page 1 of each database and runs PBKDF2 only for new salts. No client restart or relogin is needed.

## One-Time Login Capture (`tg keys login`)

On a fresh setup, make sure the desktop Telegram client is open and logged in, start `tg keys login`, and then **log out and log back in once** inside the desktop client while the command waits (default timeout: 180 seconds).

### Windows (`x86_64`)

No Administrator privileges (`sudo`) and no external debugger are required:

```powershell
tg keys login
```

- `tg` locates the current user's running desktop client and loaded database engine DLL, verifies the hook code fingerprint read-only, and sets a `DR0` CPU hardware execution breakpoint without patching client memory.
- Logging out on Windows exits the current client process. **That exit is normal**: `tg keys login` keeps waiting for the remainder of the timeout and automatically re-arms on the replacement process (whether spawned automatically or reopened by the user).
- Storage discovery checks custom paths recorded under `%APPDATA%` as well as `Documents`. For non-standard locations, set `$env:TG_DATA_DIR = 'D:\ChatData'` or pass `--db-dir`.

### macOS (`arm64`)

```bash
sudo tg keys login
```

- `tg` locates the app bundle, ad-hoc re-signs it if needed so `dtrace` can observe key derivation, relaunches it as the logged-in user (never as root) when re-signing a running app, and attaches an in-kernel `dtrace` probe that does not pause the UI.
- Fallback when `dtrace` is restricted in the environment: install Apple Command Line Tools, run `sudo DevToolsSecurity -enable`, prepare/reopen the app, and run `sudo tg keys lldb-login`.

### Linux (`x86_64` / `arm64`)

```bash
sudo tg keys login
```

- Uses a kernel `uprobe` via `tracefs` (`/sys/kernel/tracing` or `/sys/kernel/debug/tracing`) with `CONFIG_UPROBE_EVENTS`—no `gdb`, `lldb`, or `bpftrace` required.
- If `tracefs` is unmounted, mount it first: `sudo mount -t tracefs tracefs /sys/kernel/tracing`.
- All probe events and trace instances are cleaned up automatically on exit, timeout, or Ctrl-C.

## Verifying Setup (`tg doctor`)

After capturing keys, verify everything in one pass:

```bash
tg doctor
tg doctor --json
tg doctor "张三"
```

`tg doctor` checks:

1. Desktop client process status
2. Built-in HEVC image decoder (`OK (built-in)`) and built-in voice WAV decoder (`OK (built-in)`)
3. Usable keys count in `all_keys.json`
4. Source `db_storage` directory, numbered chat shards, official-account shards, key coverage (`N/N message dbs`), and live WAL count
5. Read-only snapshot open of `session.db` and `message_fts.db`
6. Optional chat resolution, message table name, and row count across shards
