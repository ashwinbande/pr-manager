#!/usr/bin/env python3
"""Serve canned responses for the fake `gh` stub, in invocation order.

Env:
  FAKEGH_RESPONSES  directory holding 001.json, 002.json, ... (required)
  FAKEGH_LOG        invocation log path (written by ../gh); the sequence
                    counter lives at FAKEGH_STATE or FAKEGH_LOG + ".seq"
  FAKEGH_STATE      sequence-counter file (default: FAKEGH_LOG + ".seq")
  FAKEGH_FAIL_ON    1-based invocation number that exits 1 instead of
                    serving a response (simulates a gh failure)

Exit 42 means the harness itself was misconfigured or ran out of canned
responses; tests should fail loudly on that, never silently pass.
"""
import os
import sys


def main() -> int:
    responses = os.environ.get("FAKEGH_RESPONSES", "")
    if not responses:
        print("fakegh: FAKEGH_RESPONSES is not set", file=sys.stderr)
        return 42

    log = os.environ.get("FAKEGH_LOG", "")
    state = os.environ.get("FAKEGH_STATE") or (log + ".seq" if log else "")
    seq = 0
    if state and os.path.exists(state):
        with open(state) as fh:
            text = fh.read().strip()
            seq = int(text) if text else 0
    seq += 1
    if state:
        with open(state, "w") as fh:
            fh.write(str(seq))

    fail_on = os.environ.get("FAKEGH_FAIL_ON", "")
    if fail_on and seq == int(fail_on):
        print(f"fakegh: simulated gh failure on invocation {seq}", file=sys.stderr)
        return 1

    path = os.path.join(responses, f"{seq:03d}.json")
    if not os.path.exists(path):
        print(
            f"fakegh: no canned response #{seq} ({path}) for argv: {sys.argv[1:]}",
            file=sys.stderr,
        )
        return 42
    with open(path) as fh:
        sys.stdout.write(fh.read())
    return 0


if __name__ == "__main__":
    sys.exit(main())
