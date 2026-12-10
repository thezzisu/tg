## Cross-platform self-contained CLI and version-matched agent skills

- **Windows x86_64 support**: `tg` now builds and runs natively on Windows x86_64 (`CGO_ENABLED=0`), including `%APPDATA%` and `Documents` storage auto-detection, private snapshot copies, and zero-modification `DR0` hardware-breakpoint `tg keys login` capture that stays armed across client logout restarts.
- **Zero external runtime dependencies**:
  - Embedded SQLCipher WebAssembly engine (`CGO_ENABLED=0`) with no system SQLite, SQLCipher, or OpenSSL dependency.
  - Pure-Go HEVC (`tggf`) image and sticker decoding to JPEG, eliminating the external `ffmpeg` requirement.
  - Embedded WebAssembly native voice decoding to 24 kHz WAV in memory, eliminating external voice decoder installation.
- **Agent-aligned CLI and skills**:
  - `tg skills` (`list`, `get [--ref|--full|--all]`, `path`, `install [--dir|--stub]`, plus `npx skills add xiaotianxt/tg` discovery stub) serves version-matched workflows and references directly from the binary.
  - Global `--json` (`TG_JSON=1`) structured output across commands, `tg mcp call <tool> [<json>|-]` for one-shot MCP tool invocation, and native `fish`, `zsh`, `bash`, and `powershell` completions.
