#!/usr/bin/env python3
"""Writes a small actions.log to stdout, timestamped relative to NOW_EPOCH (seconds, UTC).

Used by cli-parity.sh so notifications and hooks log see recent fired notifications.
"""
import datetime
import json
import os

NOW = int(os.environ["NOW_EPOCH"])


def ts(ago):
    stamp = datetime.datetime.fromtimestamp(NOW - ago, datetime.timezone.utc)
    return stamp.strftime("%Y-%m-%dT%H:%M:%SZ")


PR = "https://github.com/acme/api/pull/3"
LINES = [
    {"ts": ts(7200), "event": "pr_merged", "pr_url": PR, "rendered_command": "echo tick",
     "exit_code": 0, "timed_out": False, "duration_ms": 5, "stdout_tail": "tick\n",
     "stderr_tail": "", "via": "daemon", "scope": "pr", "feature": "checkout", "kind": "command"},
    {"ts": ts(3600), "event": "pr_merged", "pr_url": PR, "rendered_command": "PR 3 done",
     "exit_code": 0, "timed_out": False, "duration_ms": 0, "stdout_tail": "", "stderr_tail": "",
     "via": "daemon", "scope": "pr", "feature": "checkout", "kind": "notify",
     "rendered_notify_title": "PR", "notify_title": "PR", "notify_body": "done"},
    {"ts": ts(1800), "event": "ci_failed", "pr_url": PR, "rendered_command": "false",
     "exit_code": 1, "timed_out": True, "duration_ms": 30000, "stdout_tail": "",
     "stderr_tail": "slow\nboom", "via": "keybinding", "kind": "command"},
    {"ts": ts(600), "event": "all_ci_passed", "pr_url": "", "rendered_command": "echo all checkout",
     "exit_code": 0, "timed_out": False, "duration_ms": 2, "stdout_tail": "", "stderr_tail": "",
     "via": "daemon", "scope": "feature", "feature": "checkout", "kind": "command"},
]
for line in LINES:
    print(json.dumps(line, separators=(",", ":")))
