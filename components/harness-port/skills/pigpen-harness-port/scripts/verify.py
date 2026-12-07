#!/usr/bin/env python3
"""Strict assertion runner over recorded upstream and piglet terminal captures.

Compares captured .txt, .ansi, .cursor, and .meta files from parity.py or
real_home.sh against a declarative checks JSON file (and/or built-in structural
checks such as cursor-column parity and terminal-title parity).

Exit codes:
  0  all checks passed
  1  one or more assertions failed
  2  CLI usage error, missing capture directory, or invalid checks file
"""
import argparse
import json
import os
import re
import sys


def read_capture(cap_dir, scenario, ext):
    path = os.path.join(cap_dir, f"{scenario}.{ext}")
    with open(path, encoding="utf-8") as f:
        return f.read()


def parse_meta(text):
    """Parse 'title=... cursor=x,y' meta line into {'title': ..., 'cursor': ...}."""
    text = text.strip()
    m = re.match(r"^title=(.*) cursor=(\d+,\d+)$", text)
    if not m:
        return {"title": text, "cursor": ""}
    return {"title": m.group(1), "cursor": m.group(2)}


def run_check(rule, upstream_dir, piglet_dir):
    """Evaluate one declarative assertion rule. Returns (label, ok, detail)."""
    kind = rule.get("type")
    scenario = rule.get("scenario", "")
    label = rule.get("label") or f"{scenario} {kind}"
    target = rule.get("target", "piglet")
    cap_dir = piglet_dir if target == "piglet" else upstream_dir

    try:
        if kind == "contains":
            ext = rule.get("ext", "txt")
            text = read_capture(cap_dir, scenario, ext)
            needle = rule["needle"]
            ok = needle in text
            return label, ok, "" if ok else f"missing {needle!r} in {target}/{scenario}.{ext}"

        if kind == "not_contains":
            ext = rule.get("ext", "txt")
            text = read_capture(cap_dir, scenario, ext)
            needle = rule["needle"]
            ok = needle not in text
            return label, ok, "" if ok else f"unexpected {needle!r} in {target}/{scenario}.{ext}"

        if kind == "regex":
            ext = rule.get("ext", "txt")
            text = read_capture(cap_dir, scenario, ext)
            pat = rule["pattern"]
            ok = re.search(pat, text, re.MULTILINE) is not None
            return label, ok, "" if ok else f"pattern {pat!r} not found in {target}/{scenario}.{ext}"

        if kind == "not_regex":
            ext = rule.get("ext", "txt")
            text = read_capture(cap_dir, scenario, ext)
            pat = rule["pattern"]
            ok = re.search(pat, text, re.MULTILINE) is None
            return label, ok, "" if ok else f"forbidden pattern {pat!r} matched in {target}/{scenario}.{ext}"

        if kind == "ansi_contains":
            text = read_capture(cap_dir, scenario, "ansi")
            needle = rule["needle"]
            ok = needle in text
            return label, ok, "" if ok else f"missing SGR sequence {needle!r} in {target}/{scenario}.ansi"

        if kind == "ansi_not_contains":
            text = read_capture(cap_dir, scenario, "ansi")
            needle = rule["needle"]
            ok = needle not in text
            return label, ok, "" if ok else f"unexpected SGR sequence {needle!r} in {target}/{scenario}.ansi"

        if kind == "no_fake_cursor":
            text = read_capture(cap_dir, scenario, "ansi")
            ok = "\x1b[7m \x1b[0m" not in text
            return label, ok, "" if ok else f"inverse-block fake cursor painted in {target}/{scenario}.ansi"

        if kind == "cursor_col_eq":
            up_x = read_capture(upstream_dir, scenario, "cursor").strip().split(",")[0]
            pg_x = read_capture(piglet_dir, scenario, "cursor").strip().split(",")[0]
            ok = up_x == pg_x
            return label, ok, "" if ok else f"upstream col {up_x} vs piglet col {pg_x}"

        if kind == "cursor_eq":
            up_c = read_capture(upstream_dir, scenario, "cursor").strip()
            pg_c = read_capture(piglet_dir, scenario, "cursor").strip()
            ok = up_c == pg_c
            return label, ok, "" if ok else f"upstream {up_c} vs piglet {pg_c}"

        if kind == "title_eq":
            up_t = parse_meta(read_capture(upstream_dir, scenario, "meta"))["title"]
            pg_t = parse_meta(read_capture(piglet_dir, scenario, "meta"))["title"]
            normalize = rule.get("normalize", [])
            for pair in normalize:
                up_t = re.sub(pair[0], pair[1], up_t)
                pg_t = re.sub(pair[0], pair[1], pg_t)
            ok = up_t == pg_t
            return label, ok, "" if ok else f"upstream title {up_t!r} vs piglet title {pg_t!r}"

        if kind == "line_count_eq":
            pat = rule.get("line_pattern")
            up_lines = [l for l in read_capture(upstream_dir, scenario, "txt").splitlines() if l.strip()]
            pg_lines = [l for l in read_capture(piglet_dir, scenario, "txt").splitlines() if l.strip()]
            if pat:
                rx = re.compile(pat)
                up_lines = [l for l in up_lines if rx.search(l)]
                pg_lines = [l for l in pg_lines if rx.search(l)]
            ok = len(up_lines) == len(pg_lines)
            return label, ok, "" if ok else f"upstream {len(up_lines)} lines vs piglet {len(pg_lines)} lines"

        return label, False, f"unknown check type: {kind!r}"
    except FileNotFoundError as exc:
        return label, False, f"missing capture file: {exc.filename}"


def evaluate_checks(checks, upstream_dir, piglet_dir):
    """Run all checks and return (passed_count, failures_list)."""
    passes = 0
    fails = []
    for rule in checks:
        label, ok, detail = run_check(rule, upstream_dir, piglet_dir)
        if ok:
            passes += 1
        else:
            fails.append(f"{label}: {detail}")
    return passes, fails


def build_parser():
    p = argparse.ArgumentParser(
        prog="verify.py",
        description="Run strict parity assertions over recorded upstream and piglet terminal captures.",
        epilog=(
            "Check types (JSON array of objects in --checks):\n"
            "  contains / not_contains      literal substring in .txt (or 'ext')\n"
            "  regex / not_regex            regex match in .txt (or 'ext')\n"
            "  ansi_contains / ansi_not_contains  literal SGR substring in .ansi\n"
            "  no_fake_cursor               refuses inverse-block fake cursor in .ansi\n"
            "  cursor_col_eq / cursor_eq    compare .cursor column or x,y against upstream\n"
            "  title_eq                     compare .meta pane_title (with optional 'normalize' pairs)\n"
            "  line_count_eq                compare matching non-empty line counts in .txt\n\n"
            "Exit codes:\n"
            "  0  All assertions passed\n"
            "  1  One or more assertions failed\n"
            "  2  CLI usage error or unreadable checks/directories"
        ),
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    p.add_argument("--upstream", required=True, help="Directory holding upstream <scenario>.{txt,ansi,cursor,meta} captures.")
    p.add_argument("--piglet", required=True, help="Directory holding piglet <scenario>.{txt,ansi,cursor,meta} captures.")
    p.add_argument("--checks", required=True, help="JSON file containing a list of assertion objects (or {\"checks\": [...]}).")
    p.add_argument("--json", dest="as_json", action="store_true", help="Emit machine-readable JSON summary.")
    return p


def main(argv=None):
    parser = build_parser()
    args = parser.parse_args(argv)

    for flag, path in (("--upstream", args.upstream), ("--piglet", args.piglet)):
        if not os.path.isdir(path):
            print(f"error: {flag} directory not found: {path}", file=sys.stderr)
            return 2

    try:
        with open(args.checks, encoding="utf-8") as f:
            raw = json.load(f)
    except (OSError, json.JSONDecodeError) as exc:
        print(f"error: failed to read --checks file: {exc}", file=sys.stderr)
        return 2

    checks = raw["checks"] if isinstance(raw, dict) and isinstance(raw.get("checks"), list) else raw
    if not isinstance(checks, list):
        print("error: --checks must be a JSON array or an object with a 'checks' array", file=sys.stderr)
        return 2

    passes, fails = evaluate_checks(checks, args.upstream, args.piglet)
    if args.as_json:
        print(json.dumps({"passed": passes, "failed": len(fails), "failures": fails}, indent=2))
    else:
        print(f"{passes} checks passed, {len(fails)} failed")
        for f in fails:
            print("FAIL", f)
    return 1 if fails else 0


if __name__ == "__main__":
    sys.exit(main())
