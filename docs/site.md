# Website (GitHub Pages) — maintainer notes

Source: `site/` (plain HTML/CSS/JS, no build step). Deployed by
`.github/workflows/pages.yml` (GitHub Actions artifact) to
https://ashwinbande.github.io/pr-manager/

## Preview locally

```sh
python3 -m http.server 8000 --directory site   # http://localhost:8000/
rg -n 'src="/|href="/' site/                    # must print nothing (sub-path breaks)
```

## Deploy

- Owner sets once: repo **Settings → Pages → Source = GitHub Actions**.
- Merge to `main` (deploys only from `main`) touching `site/**`
  or the workflow → `pages` run publishes `site/`.
- Verify: `gh run list --workflow pages.yml` green, then open the URL and
  check CSS/JS load (no 404s in DevTools Network).

## Keep in sync — update checklist

Site claims mirror `README.md`/`SPEC.md`. When they change, update:

- [ ] Cheat-sheet + scenario tabs ← `README.md` CLI cheat-sheet / `pr-manager --help`
- [ ] Event catalog ← `README.md` hooks section (28 PR + 9 feature events)
- [ ] Budgets ← `README.md` Budgets, with the new measure date
- [ ] TUI keys ← `SPEC.md` §9.2
- [ ] Install/completion ← `README.md` Build + completion (Rust toolchain
      1.85+, three binaries `prm`/`prm-tui`/`prm-daemon`, `scripts/install.sh`;
      zsh: completion file, do not source)
- [ ] Version ← `--version` prints the crate version (`0.1.0`), not the tag;
      update only if the site shows a version/install download
- [ ] Homebrew install ← tap `ashwinbande/homebrew-tap` (`brew tap ashwinbande/tap && brew install pr-manager`) —
      do not advertise until the formula installs the Rust tarballs (see `docs/releasing.md`)
- [ ] `og.png` regenerated from `site/og.svg` if the tagline changes

Validate every builder/example placeholder against
`PLACEHOLDERS` in `rust/crates/prm-core/src/service/scan.rs` before shipping
site changes to hooks examples.
