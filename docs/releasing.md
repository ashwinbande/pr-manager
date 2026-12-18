# Releasing — maintainer notes

Product releases are SemVer git tags on `main`: `vX.Y.Z`.
One tag builds all three binaries. First release: `v1.0.0`.

Product version is **not** these (leave them alone):

- `SPEC.md` "Version: 2.0" — spec document version.
- `schema_version` / `config_version` / `tracking_version` /
  `state_version` — all `1`, additive-only within v1 (SPEC §19).

## Bump rules

| Change | Bump |
|---|---|
| Breaking CLI/config/tracking/state/JSON shape (removed or renamed command, flag, field, hook event; changed meaning) | major: `v1.2.3` → `v2.0.0` |
| Additive feature (new command, flag, event, additive field) | minor: `v1.2.3` → `v1.3.0` |
| Fix, internal change, docs-only behaviour fix | patch: `v1.2.3` → `v1.2.4` |

Prerelease when needed: `v1.3.0-rc.1`, then `v1.3.0`.
Schema rule: an additive field does **not** bump `schema_version`;
a breaking shape change bumps product major (and may bump schema).

## Cut a release

```sh
scripts/release.sh vX.Y.Z --dry-run   # guards only, prints commands
scripts/release.sh vX.Y.Z             # cargo test + legacy-go go test, annotated tag, push tag
```

Guards: clean tree, on `main`, `HEAD == origin/main`, tag not taken
(local or remote), `cargo test --manifest-path rust/Cargo.toml` and `(cd legacy-go && go test ./...)` green.

## What the tag triggers

`.github/workflows/release.yml` (tag `v*.*.*`):

1. `cargo test --manifest-path rust/Cargo.toml` on macOS (Go is set up
   only for the parity tests that build `legacy-go/` helpers).
2. Build the Rust release binaries for darwin arm64 and amd64 (macOS
   only: the daemon manages launchd; linux tarballs are dropped).
   The binary version is the crate version, not the tag.
3. `sha256sums.txt` over the tarballs.
4. GitHub Release with **auto-generated notes** (PR titles since
   last tag; `.github/release.yml` groups by PR label — unlabelled
   PRs land in "Other Changes", title `feat:`/`fix:` prefixes carry
   the meaning). There is no maintained `CHANGELOG.md`.

Tarball layout: `pr-manager-<tag>-darwin-arm64.tar.gz` and
`pr-manager-<tag>-darwin-amd64.tar.gz`, each containing `prm`,
`prm-tui`, `prm-daemon`, symlinks
`pr-manager -> prm` and `pr-manager-daemon -> prm-daemon`, and
`pr-manager-notify.app/`. The tap formula must drop its linux urls
and install all of these side by side.

## Verify a release

```sh
gh run list --workflow release.yml        # latest run success
gh release view <tag>                     # assets + sha256sums.txt
shasum -a 256 -c sha256sums.txt           # in the download dir
./pr-manager --version                    # pr-manager <crate version>
```

## Homebrew tap bump (manual, per release)

Formula lives in `ashwinbande/homebrew-tap` (`Formula/pr-manager.rb`),
pointing at the GitHub Release tarballs. After a release publishes:

1. Get the two hashes from the release's `sha256sums.txt`.
2. In the tap repo, update both `url` lines (tag + filename) and
   their `sha256` lines. There is no `version` stanza — brew scans it
   from the URL.
3. Commit and push tap `main`. Users upgrade with
   `brew upgrade pr-manager` (once: `brew trust ashwinbande/tap` on
   recent brew).

Known audit noise: `brew audit --strict` flags the
`pr-manager-notify.app` symlink in keg `bin/` as a non-executable.
Intentional — the notify lookup is beside the resolved binary.
Installs fine; documented in the formula.

## Install from a release

Download the tarball for your Mac (arm64 or amd64), verify against
`sha256sums.txt`, put all binaries, symlinks and the
`pr-manager-notify.app` bundle side by side on your
`PREFIX`, then run `pr-manager daemon install` — see README.
