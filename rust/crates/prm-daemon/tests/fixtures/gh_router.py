#!/usr/bin/env python3
"""Fake `gh` for the poll tests. Copied to <tmp>/bin/gh and put first on PATH
for the Go helper; the Rust tests run it as `Gh.program`. Never touches GitHub.

It reads one GraphQL request on stdin, takes the repo from `variables`, and
serves that repo's next canned reply:

  FAKE_GH_RESPONSES  <dir>/<owner>__<name>/<NNN>.json, served in call order per repo
  FAKE_GH_STATE      <dir> holding one call counter file per repo
  FAKE_GH_LOG        file appended with one line per call: "<owner>/<name>"
  FAKE_GH_FAIL       "<owner>/<name>:<N>": call N for that repo exits 1

A missing reply exits 42, so a test that ran out of replies fails loudly.
"""
import json
import os
import sys


def main() -> int:
    # Review discovery calls: answer before any stdin read, log line or counter.
    if sys.argv[1:2] == ["api"]:
        if "user/teams" in sys.argv:
            sys.stdout.write("[]")
            return 0
        if "user" in sys.argv:
            sys.stdout.write('{"login": "me"}')
            return 0
        if "search/issues" in sys.argv:
            sys.stdout.write('{"total_count": 0, "incomplete_results": false, "items": []}')
            return 0
    payload = json.loads(sys.stdin.read() or "{}")
    variables = payload.get("variables") or {}
    owner = variables.get("owner", "")
    name = variables.get("name", "")
    repo = f"{owner}/{name}"
    key = f"{owner}__{name}"

    state_dir = os.environ["FAKE_GH_STATE"]
    os.makedirs(state_dir, exist_ok=True)
    counter_path = os.path.join(state_dir, key + ".count")
    count = 0
    if os.path.exists(counter_path):
        with open(counter_path) as fh:
            count = int(fh.read().strip() or "0")
    count += 1
    with open(counter_path, "w") as fh:
        fh.write(str(count))

    with open(os.environ["FAKE_GH_LOG"], "a") as fh:
        fh.write(repo + "\n")

    fail = os.environ.get("FAKE_GH_FAIL", "")
    if fail and fail == f"{repo}:{count}":
        print(f"fake gh: simulated failure for {repo} call {count}", file=sys.stderr)
        return 1

    path = os.path.join(os.environ["FAKE_GH_RESPONSES"], key, f"{count:03d}.json")
    if not os.path.exists(path):
        print(f"fake gh: no canned reply for {repo} call {count} ({path})", file=sys.stderr)
        return 42
    with open(path) as fh:
        sys.stdout.write(fh.read())
    return 0


if __name__ == "__main__":
    sys.exit(main())
