#!/usr/bin/env python3
"""Normalises CLI parity output. Usage:

  cli-normalize.py canon <file> <root>...     canonical JSON (sorted keys), else raw text
  cli-normalize.py text <file> <root>...      raw text with roots replaced
  cli-normalize.py gh-argv <file> <root>...   text with the known awaiting-reply field removed

Timestamps within 3 days of now become <NOW...>; their shape (fraction,
Z or offset) is kept. Each root (a temp dir) becomes <ROOT>.
Env: PRM_NOW_EPOCH (seconds, UTC).
"""
import datetime
import json
import os
import re
import sys

TS = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})")
NOW = datetime.datetime.fromtimestamp(int(os.environ["PRM_NOW_EPOCH"]), datetime.timezone.utc)


def parse(s):
    # Python 3.9 has no Z suffix and few fraction digits.
    core, zone = re.match(r"(.*?)(Z|[+-]\d{2}:\d{2})$", s).groups()
    frac = ""
    if "." in core:
        core, frac = core.split(".")
        frac = "." + frac[:6].ljust(6, "0")
    base = datetime.datetime.strptime(core, "%Y-%m-%dT%H:%M:%S")
    offset = datetime.timedelta(0)
    if zone != "Z":
        sign = 1 if zone[0] == "+" else -1
        hh, mm = zone[1:].split(":")
        offset = sign * datetime.timedelta(hours=int(hh), minutes=int(mm))
    t = base.replace(tzinfo=datetime.timezone.utc) - offset
    return t + datetime.timedelta(microseconds=int(frac[1:]) if frac else 0)


def ts_sub(m):
    s = m.group(0)
    if abs((parse(s) - NOW).total_seconds()) <= 3 * 86400:
        shape = ("frac" if m.group(1) else "") + ("Z" if s.endswith("Z") else "off")
        return "<NOW:" + shape + ">"
    return s


def _replace_path(text, path, token):
    # macOS resolves /var to /private/var in some outputs; both spellings name one path.
    if path:
        text = text.replace("/private" + path, token).replace(path, token)
    return text


def roots_sub(text, roots):
    # The lean daemon sibling is named per build (Go: pr-manager-daemon, Rust: prm-daemon).
    # Collapse its whole absolute path first, before the bin/tmp roots rewrite it.
    text = re.sub(r"[^\s\"]*/(pr-manager-daemon|prm-daemon)\b", "<SIBLING>", text)
    text = re.sub(r"pr-manager-daemon|prm-daemon", "<SIBLING>", text)
    for r in roots:
        text = _replace_path(text, r, "<ROOT>")
    for key in ("PRM_BIN_GO", "PRM_BIN_RS"):
        text = _replace_path(text, os.environ.get(key, ""), "<BIN>")
    text = _replace_path(text, os.environ.get("PRM_TMP", ""), "<TMP>")
    # Versions differ by design: Go stamps a VCS revision, Rust uses the Cargo version.
    text = re.sub(r"pr-manager (dev \([0-9a-f]+\)|\d+\.\d+\.\d+)", "pr-manager <VERSION>", text)
    return text


def norm_text(text, roots):
    # Run durations are timing noise: text "duration=5ms" and log/JSON "duration_ms":5.
    text = re.sub(r"duration=\d+ms", "duration=<MS>", text)
    text = re.sub(r'"duration_ms":\d+', '"duration_ms":<MS>', text)
    return roots_sub(TS.sub(ts_sub, text), roots)


def norm_obj(o, roots):
    if isinstance(o, dict):
        return {k: ("<MS>" if k == "duration_ms" else norm_obj(v, roots)) for k, v in o.items()}
    if isinstance(o, list):
        return [norm_obj(v, roots) for v in o]
    if isinstance(o, str):
        return norm_text(o, roots)
    return o


def main():
    mode, path, roots = sys.argv[1], sys.argv[2], sys.argv[3:]
    with open(path, encoding="utf-8", errors="replace") as fh:
        text = fh.read()
    if mode == "gh-argv":
        # Rust asks for each thread's last comment (awaiting-reply count); Go does not.
        # That one known field is removed from the GraphQL text before comparing.
        text = text.replace(" comments(last: 1) { nodes { author { login } } }", "")
        text = re.sub(r"pr-manager-body-\d+\.txt", "pr-manager-body-<N>.txt", text)
        sys.stdout.write(norm_text(text, roots))
    elif mode == "canon":
        try:
            obj = json.loads(text)
        except ValueError:
            sys.stdout.write(norm_text(text, roots))
            return
        sys.stdout.write(json.dumps(norm_obj(obj, roots), sort_keys=True, indent=1, ensure_ascii=False) + "\n")
    else:
        sys.stdout.write(norm_text(text, roots))


if __name__ == "__main__":
    main()
