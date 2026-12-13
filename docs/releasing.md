# Releasing — maintainer notes

Product releases are SemVer git tags on `main`: `vX.Y.Z`.
One tag stamps both binaries. First release: `v1.0.0`.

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
scripts/release.sh vX.Y.Z             # go test ./..., annotated tag, push tag
```

Guards: clean tree, on `main`, `HEAD == origin/main`, tag not taken
(local or remote), `go test ./...` green.

## What the tag triggers

`.github/workflows/release.yml` (tag `v*.*.*`):

1. `go test ./...`
2. Build both binaries with `-X main.version=<tag>` for
   darwin/linux × arm64/amd64. Darwin builds on a macOS runner so
   the tarball bundles `pr-manager-notify.app`.
3. `sha256sums.txt` over the tarballs.
4. GitHub Release with **auto-generated notes** (PR titles since
   last tag; `.github/release.yml` groups by PR label — unlabelled
   PRs land in "Other Changes", title `feat:`/`fix:` prefixes carry
   the meaning). There is no maintained `CHANGELOG.md`.

Tarball layout: `pr-manager-<tag>-<goos>-<goarch>.tar.gz`
containing `pr-manager`, `pr-manager-daemon`, and on darwin
`pr-manager-notify.app/`.

## Verify a release

```sh
gh run list --workflow release.yml        # latest run success
gh release view <tag>                     # assets + sha256sums.txt
shasum -a 256 -c sha256sums.txt           # in the download dir
./pr-manager --version                    # pr-manager vX.Y.Z
```

## Homebrew tap bump (manual, per release)

Formula lives in `ashwinbande/homebrew-tap` (`Formula/pr-manager.rb`),
pointing at the GitHub Release tarballs. After a release publishes:

1. Get the four hashes from the release's `sha256sums.txt`.
2. In the tap repo, update all four `url` lines (tag + filename) and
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

Download the tarball for your OS/arch, verify against
`sha256sums.txt`, put both binaries (and on macOS the
`pr-manager-notify.app` bundle, beside the binaries) on your
`PREFIX`, then run `pr-manager daemon install` — see README.

Building from a tagged checkout also stamps the version:
`scripts/install.sh` passes `-X main.version=<tag>` when
`git describe --tags --exact-match` succeeds.
