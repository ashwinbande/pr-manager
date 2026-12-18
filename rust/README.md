# pr-manager, Rust port

Crates under `rust/crates/`:

- `prm-core`: state, hooks, schedules, service layer.
- `prm-cli`: the `prm` binary (CLI). Bare `prm` opens the TUI.
- `prm-tui`: the TUI binary, launched by `prm`.
- `prm-daemon`: the daemon library and `prm-daemon` binary.

The Go reference implementation lives in `legacy-go/` (build: `cd legacy-go && go build ./...`).

## Build

```sh
cargo build --release --manifest-path rust/Cargo.toml
```

## Run

```sh
# TUI (reads ~/.config/pr-manager unless --config-dir is given)
cargo run -p prm-tui -- --config-dir <dir>

# CLI, same as the Go pr-manager commands
cargo run -p prm-cli -- <command> [--json]
cargo run -p prm-cli -- commands --json

# daemon, in the foreground
cargo run -p prm-cli -- daemon run
```

Notifications use the bundled `pr-manager-notify.app` helper (own icon, click opens the PR).
Build it once into `rust/target/release/`:

```sh
bash rust/scripts/build-notify-app.sh
```

`prm daemon install` writes the launchd plist. Its binary is the `prm-daemon`
sibling of `prm`.

## Test

```sh
cargo test --manifest-path rust/Cargo.toml
cargo clippy --manifest-path rust/Cargo.toml --all-targets -- -D warnings
cargo fmt --manifest-path rust/Cargo.toml --check
```

## Parity

Both scripts build the Go binary from this repo into a temp dir. They run on
temp copies of config and fake `gh`/`launchctl`, never on your real config.

```sh
# TUI and core fixtures against Go
bash rust/scripts/parity.sh rust/crates/prm-core/tests/fixtures/edges

# every CLI command path in the Go catalog, JSON and text
bash rust/scripts/cli-parity.sh
```

`cli-parity.sh` ends with `CLI PARITY OK` on success. Known differences are
listed in `.superpowers/sdd/2026-12-16-rust-stages-2-5/task-10-report.md`.

## TUI keys

`j`/`k` move, `enter` open a PR or feature (expand a row of several PRs), `space` expand, `tab` switch tabs, `esc` back, `q` quit from the home screen.
