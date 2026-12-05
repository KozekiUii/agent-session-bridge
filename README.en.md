# Agent Session Bridge (`asb`)

English · [简体中文](README.md)

**`asb`** is a zero-dependency, offline-first local bridge for browsing, inspecting, exporting, and migrating coding-agent sessions across **Claude Code**, **Codex**, **Pi**, **Antigravity Desktop**, and **Antigravity CLI**.

- **Single portable binary**: Pure Go (`CGO_ENABLED=0`). Double-click `asb.exe` on Windows (or run `asb ui`) to open the embedded Apple Liquid Glass local workbench in your browser.
- **Explicit migration modes**: Switch cleanly between **Native write (`native`)** and **Markdown handoff (`handoff`)**, with batch selection, dry-run preview (`--dry-run`), and one-click resume command copy.
- **Local-only security**: Zero telemetry, zero external network assets; binds strictly to loopback (`127.0.0.1` / `::1`) with a per-launch 256-bit token, strict Host / Origin / `Sec-Fetch-Site` / CSP (`style-src 'self'`), zero `innerHTML`, and sidecar-free read-only SQLite snapshots.

---

## Quick Start

### Option 1: Prebuilt Windows Executable

1. Download `asb-windows-amd64.exe` (or `asb_<version>_windows_amd64.zip`) from [GitHub Releases](https://github.com/KozekiUii/agent-session-bridge/releases).
2. **Double-click `asb.exe`** (or run `asb` / `asb ui` in a terminal) to launch the local Web UI.
3. Select sessions, pick a target tool, and choose either:
   - **Native (`native`)** — writes directly into the target tool's native session store.
   - **Handoff (`handoff`)** — writes a structured Markdown handoff under `~/.asb/handoffs/` and gives you a ready-to-paste resume prompt.
4. Click **关闭服务 (Shutdown)** in the top bar when done to terminate the local server cleanly.

### Option 2: CLI Usage

```powershell
# Inspect installed endpoints, versions, session counts, and running status
asb doctor

# List sessions across all directories
asb list --all

# Inspect session structure statistics (no transcript bodies printed)
asb inspect claude:11111111

# Dry-run before writing anything
asb migrate pi:01a23fd6 --to claude --dry-run

# Migrate in native or handoff mode
asb migrate pi:01a23fd6 --to codex --mode native
asb migrate claude:11111111 --to agy-desktop --mode handoff

# Export a session to Markdown or normalized IR JSON
asb export claude:11111111 --format md -o handoff.md

# Launch the local Web UI explicitly
asb ui [--addr 127.0.0.1:0] [--no-open]
```

Every command supports repeatable `--home <tool>=<dir>` overrides and `--json` output where applicable.

---

## Endpoint Matrix (Windows v1)

| Endpoint | Tool ID | Read | Write (`native`) | Write (`handoff`) | Default Mode | Notes |
| :--- | :--- | :---: | :---: | :---: | :---: | :--- |
| **Claude Code** | `claude` | Yes | Yes | Yes | `native` | Native JSONL read/write |
| **Codex** | `codex` | Yes | Yes | Yes | `native` | Supports `.jsonl` and `.jsonl.zst` |
| **Pi** | `pi` | Yes | Yes | Yes | `native` | Native session tree JSONL read/write |
| **Antigravity CLI** | `agy-cli` | Yes | Yes (`1.5.23` verified) | Yes | `handoff` | Running-process guard + reversible 4-step publish |
| **Antigravity Desktop** | `agy-desktop` | Yes | Experimental (`--experimental`) | Yes | `handoff` | Close Desktop before native write; syncs project registry |

> Windows (`amd64` / `arm64`) is the v1 validated platform. Because `asb` is pure Go (`modernc.org/sqlite`, `CGO_ENABLED=0`), portable builds for macOS and Linux are also provided.

---

## Safety & Exit Codes

- **Loopback-only Web UI**: Rejects non-loopback `--addr`, validates `Host`, `Origin`, `Sec-Fetch-Site`, and constant-time `X-ASB-Token`, scrubs `?token=` from the URL into `sessionStorage`, and enforces strict CSP with zero inline scripts/styles.
- **Sidecar-free SQLite reads**: Never leaves `-wal` or `-shm` sidecar artifacts on idle Antigravity databases.
- **Manifests without secrets**: Writes structural manifests to `~/.asb/manifests/` without duplicating raw transcript contents.

| Exit Code | Meaning |
| :---: | :--- |
| `0` | Success |
| `1` | General runtime error / not found |
| `2` | Usage or argument error |
| `3` | Source session is actively changing; retry later |
| `4` | Unsupported format or unverified version (pass `--experimental` or use `handoff`) |
| `5` | Target application is running; native write safely blocked |

---

## Build From Source

Requires Go 1.26+:

```powershell
go test -count=1 ./...
$env:CGO_ENABLED="0"
go build -trimpath -ldflags="-s -w -X main.version=v0.1.0" -o asb.exe ./cmd/asb
```

---

## Contributors

This project is co-authored through human-AI collaboration:

- **[KozekiUii](https://github.com/KozekiUii)** — Creator, product direction, architecture decisions, and live-machine verification
- **[Gemini (Google Antigravity)](https://github.com/apps/gemini-code-assist)** — Co-author, adapter & Web UI engineering, automated tests, and code review

## Acknowledgements

- Inspired in part by [xhluca/session-migrate](https://github.com/xhluca/session-migrate) (MIT) for cross-agent session migration concepts and format analysis.
- Web UI visual system and fluid motion guided by Apple Liquid Glass design references (`naplesblue/apple-design-skill`, `emilkowalski/skills`).

## License

[MIT](LICENSE)
