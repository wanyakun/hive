# Contributing to Hive

Thank you for your interest in contributing to **Hive**!

## Repository Layout

- `cmd/hive/`: CLI entrypoint (`hive`, `hived`, MCP server, terminal cockpit, desktop launcher)
- `internal/`: Go microkernel daemon (`daemon`, `store`, `driver`, `worktree`, `tui`, `cockpit`, `fsview`, `mcpserver`)
- `desktop/hive-gpui/`: Native Rust GPUI desktop workbench (`alacritty_terminal`, `hive-pty-host`, `syntect`, `updater`, on-demand `wry`)
- `docs/`: Architecture blueprints, feature matrix, and [UI Design System](./docs/09-ui-design-system.md)
- `scripts/`: Build, packaging, and local macOS code signing scripts

## Development & Testing

### Go Core (`hived` + CLI + TUI)
```bash
go test -race -count=1 ./...
make build
```

### Rust Desktop (`desktop/hive-gpui`)
```bash
cargo test --release --manifest-path desktop/hive-gpui/Cargo.toml
cargo build --release --manifest-path desktop/hive-gpui/Cargo.toml
```

### macOS App Bundle
```bash
bash scripts/build-macos-app.sh
```

## Guidelines

1. **Follow the UI Design System**: Any desktop UI changes must follow the typography scale, standard input/button sizing, monochrome icon discipline, overlay `.occlude()` isolation, and leading status-dot row anatomy specified in [`docs/09-ui-design-system.md`](./docs/09-ui-design-system.md).
2. **Keep Tests Green & Warning-Free**: Both `go test ./...` and `cargo test --release` must pass with zero compiler warnings.
3. **Never Hardcode Personal Paths or Secrets**: Keep tests isolated inside `t.TempDir()` / `tempfile::tempdir()`.
4. **License**: All contributions are licensed under Apache-2.0.
