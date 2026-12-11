# Fake-`gh` harness (SPEC §16)

`gh` in this directory is a stub placed first on `PATH` by tests. No test
may touch real GitHub.

Protocol:

- `FAKEGH_LOG` (required): file every invocation is recorded to, as
  `argv:` + `stdin:` blocks (`=== invocation ===` … `=== end invocation ===`).
  Tests assert on argv/stdin from this file.
- `FAKEGH_RESPONSES` (required): directory of canned responses served in
  invocation order — `001.json` for the 1st invocation, `002.json` for the
  2nd, … Committed scenarios live under `scenarios/<name>/`; tests may
  instead generate a scenario directory in a temp dir (e.g. >100-PR chunking).
- `FAKEGH_STATE`: sequence-counter file (default `$FAKEGH_LOG.seq`, kept in
  the test's temp dir, never in the fixture dir).
- `FAKEGH_FAIL_ON`: 1-based invocation number that exits 1 with a simulated
  failure instead of serving a response.
- A missing canned response exits 42 so harness mistakes fail loudly.

The stub captures stdin to a temp file, records it, then feeds it to
`fakegh.py` (python3 resolved from the remainder of `PATH`).

Committed scenarios: `basic` (CheckRun rollup, user+team review requests,
unresolved threads), `pagination` (latestReviews across 2 pages),
`statuscontext` (legacy StatusContext rollup), `nullrollup` (null
statusCheckRollup), `nullauthor` (latestReview with null author).
