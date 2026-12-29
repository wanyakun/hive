# Hive

**Native GPU-accelerated multi-agent workbench & session orchestrator for heterogeneous AI CLIs.**

[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](./LICENSE)
[![Go](https://img.shields.io/badge/Go-1.23+-00ADD8.svg)](https://go.dev/)
[![Rust](https://img.shields.io/badge/Rust-GPUI_Native-orange.svg)](https://www.rust-lang.org/)

English | [简体中文](./README.zh-CN.md)

---

## Why Hive?

Modern engineering workflows routinely pair heterogeneous AI coding CLIs (**Antigravity `agy`**, **Claude Code `claude`**, **OpenAI `codex`**, **Gemini CLI**, etc.) across single repositories, linked Git worktrees, and multi-repository workspaces. Hive unifies them inside a **native Rust GPUI desktop app** (`Hive.app`) and an **isomorphic terminal cockpit** (`hive`) backed by a single lightweight local Go microkernel (`hived`).

- **Zero-Electron Native GPU Performance**: Built with Rust `GPUI` (Metal / Vulkan / DX12) + `alacritty_terminal` + `syntect` + native `image` decoding. Zero Electron overhead, zero resident WebViews (local `wry` child WebView spawns strictly on-demand for Web/PDF tabs and destroys immediately on close).
- **100% Native Agent CLI Fidelity**: Interact directly inside official vendor CLIs with full slash commands, `@file` autocomplete, native CJK IME, true-monospace CoreText metric guard, clipboard text & screenshot paste (`⌘V`), and clickable `path:line:col` / URL link popovers.
- **Zero-Interruption Live Updates (`hive-pty-host`)**: Interactive PTY sessions are hosted inside an out-of-process detached daemon (`hive-pty-host`) with a 512 KB ANSI replay ring buffer. Updating or relaunching `Hive.app` keeps all running terminals and AI chats alive and reattaches seamlessly.
- **First-Class `Hive Session` Isolation (Zero Forced Worktrees)**: Open any plain folder, single Git repo, multi-repo directory, or linked worktree directly without mandatory worktree copies. Run multiple isolated sessions per project, with optional multi-agent team governance (write leases, `#seq` shared message board, global `PLAN`, and `TerminalBridge` headless/interactive co-driving).
- **Native Multi-Repo Projects**: Group related repositories (backend services, Android, iOS, web) into one workspace and attach selected sub-repositories to a session via native CLI `--add-dir`.
- **Full Built-In Workbench**: Side-by-side split panes (`⌘D`), editable code & Markdown views (Reading / Split / Source with formatting toolbar), Unified & Side-by-Side Git Diff, arbitrary-depth File Explorer, Source Control (`Stage / Unstage / Discard / Commit / Fetch / Pull / Push`), Local Agent Session History across providers, and weekly LLM quota tracking.

---

## Architecture

```mermaid
flowchart LR
    subgraph Desktop["Hive Desktop (Rust GPUI)"]
        UI["GPUI Metal/GPU Shell\nLeft Tree · Center Split Panes · Right Inspector"]
        Term["alacritty_terminal Canvas\nCJK Wide Alignment · True-Monospace Guard"]
        Editor["CodeEditor + Markdown + Diff + On-Demand wry"]
        Upd["Lossless In-App Updater\nGitHub Releases + SHA256 + codesign"]
    end

    subgraph TerminalUI["Hive Terminal (Go BubbleTea)"]
        TUI["Isomorphic 3-Column TUI\nhive / tmux -L hive Cockpit"]
    end

    subgraph Daemons["Detached Local Daemons (Survive GUI Restart/Update)"]
        PtyHost["hive-pty-host (~/.hive/pty-host.sock)\nDetached PTYs + 512KB ANSI Ring Replay"]
        Hived["hived (~/.hive/hive.sock)\nSQLite WAL · Sessions · Write Lease · Board · MCP"]
    end

    UI --> Term
    UI --> Editor
    Term <-->|Binary Frame Stream| PtyHost
    UI <-->|Unix Socket JSON-RPC + Event Stream| Hived
    TUI <-->|Unix Socket JSON-RPC| Hived
    PtyHost --> CLIs["Native Agent CLIs\n(agy / claude / codex / shell)"]
    Hived --> CLIs
```

---

## Installation & Quick Start

### Option 1: Download Official Release from GitHub Releases (Recommended)

Visit the [GitHub Releases](https://github.com/wanyakun/hive/releases/latest) page to download pre-built binaries with SHA-256 verification (`checksums.txt`):

- **macOS Desktop (`Hive.app`, Apple Silicon)**: Download `Hive-Desktop-<version>-macos-arm64.dmg`, open it, and drag **Hive** into `/Applications` (or `~/Applications`).
  - *First launch note*: If macOS Gatekeeper warns that the build is not notarized, right-click `Hive.app` → **Open**, or run:
    ```bash
    xattr -dr com.apple.quarantine /Applications/Hive.app
    ```
  - Subsequent updates can be installed directly in-app (**Hive → Check for Updates…**) with zero terminal interruption via `hive-pty-host`.
- **Pre-built `hive` CLI (`darwin` / `linux` / `windows`, `arm64` & `amd64`)**: Download `hive_<version>_<os>_<arch>.tar.gz` (or `.zip` on Windows), unpack `hive`, and run `hive install`.

### Option 2: One-Line Install Script

Install the `hive` CLI + daemon (`hived`) from the latest GitHub Release:
```bash
curl -fsSL https://raw.githubusercontent.com/wanyakun/hive/main/scripts/install.sh | sh
```

Install both the `hive` CLI and the macOS desktop app (`~/Applications/Hive.app`) in one command:
```bash
curl -fsSL https://raw.githubusercontent.com/wanyakun/hive/main/scripts/install.sh | sh -s -- --desktop
```

Launch the isomorphic 3-column terminal cockpit or desktop app from any repository or folder:
```bash
hive           # Terminal 3-column workbench
hive desktop   # Open current project in Hive.app
hive doctor    # Verify CLI, hived, tmux, and agent CLIs
```

### Option 3: Build from Source (Developers)

Requires **Go 1.23+** (and **Rust stable** + Xcode Command Line Tools for macOS Desktop):

```bash
git clone https://github.com/wanyakun/hive.git
cd hive

# 1. Build & install hive CLI + hived
make install
hive doctor

# 2. Build & install native macOS Desktop (Hive.app)
bash scripts/build-macos-app.sh
ditto bin/Hive.app ~/Applications/Hive.app
open ~/Applications/Hive.app
```

> **Stable Local Code Signing**: `scripts/build-macos-app.sh` automatically invokes `scripts/ensure-macos-signing-cert.sh` on local macOS machines to create/reuse a persistent signing identity (`Hive Local Code Signing`) in your login keychain so macOS TCC folder permissions remain intact across rebuilds and lossless updates.

#### Release Cadence & Publishing (Maintainers)

Ordinary commits pushed to `main` only run CI checks and **never** trigger a release automatically. Official GitHub Releases (`.github/workflows/release.yml`) are built on two controlled triggers:

1. **Weekly Scheduled Release**: Every **Thursday at 17:00 (UTC+8)** (`09:00 UTC`), GitHub Actions checks if `main` has new commits since the latest `v*` tag. If there are new commits, it automatically bumps the patch version, tags `main`, builds all 6 CLI targets + macOS `Hive-Desktop-<version>-macos-arm64.dmg` & `.zip` + `checksums.txt`, and publishes a GitHub Release; if there are no new commits, the run skips cleanly.
2. **On-Demand Manual Release**: Trigger **Actions → Release → Run workflow** (choosing `patch` / `minor` / `major`, or entering an explicit `vX.Y.Z` tag), or push a new annotated tag:

```bash
git tag -a v0.3.1 -m "Release v0.3.1"
git push origin v0.3.1
```

---

## Keyboard Shortcuts (Desktop)

| Shortcut | Action |
| :--- | :--- |
| `⌘K` | Global Command Palette (switch sessions, tabs, themes, actions) |
| `⌘P` | Quick Open File across current workspace |
| `⌘T` | New Shell Terminal Tab |
| `⌘D` | Toggle Side-by-Side Split Pane |
| `⌘W` | Close Active Tab (protects left terminal when right preview is focused) |
| `⌘F` | In-Pane Find (Terminal scrollback, Code, Markdown, Diff) |
| `⌘S` | Save Active Code / Markdown Editor |
| `⌘C` / `⌘V` | Copy / Paste Text or Clipboard Screenshot into Terminal / Editor |
| `⌘,` | Open Settings (Appearance, Themes, Agents, Storage) |
| `⌘Q` / `⌥⌘Q` | Quit Window (keep sessions) / Quit Completely (close all desktop PTYs) |

---

## Documentation

- [Documentation Index](./docs/README.md)
- [Hive UI Design System & Visual Standards](./docs/09-ui-design-system.md)
- [Multi-Repo Workspace Architecture](./docs/08-multi-repo-workspace-architecture.md)
- [Full Atomic Feature Matrix](./docs/07-full-feature-breakdown-and-alignment.md)
- [Hive V2 Architecture Blueprint](./docs/04-hive-v2-architecture.md)
- [Contributing Guide](./CONTRIBUTING.md)

---

## License

Apache License 2.0 — see [LICENSE](./LICENSE).
