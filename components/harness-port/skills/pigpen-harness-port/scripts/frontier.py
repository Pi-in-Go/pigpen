#!/usr/bin/env python3
"""Inventory counter, frontier tracker, and schema validator for harness ports.

Reads one or more inventory directories containing:
  - <node>.jsonl         upstream inventory rows (one JSON object per line)
  - <node>.frontier.json sub-areas not yet inventoried (JSON array of {path, ...})
  - COVERED.tsv          tab-separated `<child path>\\t<node slug | deferred:<reason>>`
  - port-*.jsonl         port agent claim files (override base inventory rows)
  - STATUS.jsonl         integration-verified statuses (override all claim files)

Exit codes:
  0  all checks passed and no unassigned frontier remains (or --allow-frontier)
  1  validation errors or unassigned frontier remain
  2  CLI usage / missing directory error
"""
import argparse
import collections
import glob
import json
import os
import re
import sys

VALID_STATUSES = frozenset({
    "missing",
    "partial",
    "ported",
    "ported-unverified",
    "host",
    "designed-out",
    "not-applicable",
})

VALID_AREAS = frozenset({"ui", "ux", "backend"})

# Port agents sometimes emit legacy synonyms; normalize them when counting,
# while strict validation requires canonical statuses in STATUS.jsonl and nodes.
STATUS_ALIASES = {
    "closed": "ported",
    "done": "ported",
    "open": "missing",
}

ABS_LOCAL_RE = re.compile(
    r"(?:^|[\s\"'(=])(?:/(?:Users|home|tmp|var|private|opt|root)/|[A-Za-z]:\\)"
)


def is_absolute_local_path(value, *, prose=False):
    """Return True if value looks like an absolute local filesystem path.

    For path fields (prose=False), any leading '/', '~', or Windows drive letter
    is rejected. For prose fields (title, observe, evidence), only concrete
    machine-local path prefixes (e.g. /Users/, /home/, /tmp/, C:\\) are rejected
    so slash commands like '/help popup' remain valid.
    """
    if not isinstance(value, str) or not value:
        return False
    if not prose and (value.startswith("/") or value.startswith("~") or re.match(r"^[A-Za-z]:[\\/]", value)):
        return True
    return bool(ABS_LOCAL_RE.search(value))


def load_jsonl(path):
    """Load a JSONL file, returning [(line_no, obj), ...]."""
    rows = []
    with open(path, encoding="utf-8") as f:
        for line_no, raw in enumerate(f, start=1):
            line = raw.strip()
            if not line:
                continue
            try:
                obj = json.loads(line)
            except json.JSONDecodeError as exc:
                raise ValueError(f"{path}:{line_no}: invalid JSON: {exc}") from exc
            if not isinstance(obj, dict):
                raise ValueError(f"{path}:{line_no}: expected JSON object, got {type(obj).__name__}")
            rows.append((line_no, obj))
    return rows


def validate_inventory_dir(inv_dir):
    """Validate node rows, port claims, STATUS.jsonl, and frontier files.

    Returns a list of human-readable error strings (empty if valid).
    """
    errors = []
    seen_ids = {}
    node_paths = sorted(
        p for p in glob.glob(os.path.join(inv_dir, "*.jsonl"))
        if not os.path.basename(p).startswith("port-") and os.path.basename(p) != "STATUS.jsonl"
    )

    for path in node_paths:
        rel = os.path.basename(path)
        try:
            entries = load_jsonl(path)
        except ValueError as exc:
            errors.append(str(exc))
            continue
        for line_no, row in entries:
            loc = f"{rel}:{line_no}"
            row_id = row.get("id")
            if not isinstance(row_id, str) or not row_id.strip():
                errors.append(f"{loc}: missing or empty 'id'")
            else:
                if row_id in seen_ids:
                    errors.append(f"{loc}: duplicate id '{row_id}' (first seen at {seen_ids[row_id]})")
                else:
                    seen_ids[row_id] = loc

            area = row.get("area")
            if area not in VALID_AREAS:
                errors.append(f"{loc}: invalid area {area!r} (expected one of {sorted(VALID_AREAS)})")

            status = row.get("status")
            if status not in VALID_STATUSES:
                errors.append(f"{loc}: unknown status {status!r} (expected one of {sorted(VALID_STATUSES)})")

            upstream = row.get("upstream")
            if not isinstance(upstream, str) or not upstream.strip():
                errors.append(f"{loc}: missing or empty 'upstream' path")
            elif is_absolute_local_path(upstream):
                errors.append(f"{loc}: 'upstream' must be repo-relative, not an absolute local path: {upstream!r}")

            piglet = row.get("piglet")
            if piglet is not None:
                if not isinstance(piglet, str):
                    errors.append(f"{loc}: 'piglet' must be a string or null")
                elif is_absolute_local_path(piglet):
                    errors.append(f"{loc}: 'piglet' must be repo-relative, not an absolute local path: {piglet!r}")

            for field in ("kind", "title", "observe"):
                val = row.get(field)
                if not isinstance(val, str) or not val.strip():
                    errors.append(f"{loc}: missing or empty {field!r}")
                elif is_absolute_local_path(val, prose=True):
                    errors.append(f"{loc}: {field!r} contains an absolute local path: {val!r}")

            differs = row.get("differs")
            if differs is not None and not isinstance(differs, str):
                errors.append(f"{loc}: 'differs' must be a string or null")

    # Validate port-*.jsonl and STATUS.jsonl
    claim_paths = sorted(glob.glob(os.path.join(inv_dir, "port-*.jsonl")))
    status_path = os.path.join(inv_dir, "STATUS.jsonl")
    override_files = [(p, False) for p in claim_paths]
    if os.path.exists(status_path):
        override_files.append((status_path, True))

    for path, is_status in override_files:
        rel = os.path.basename(path)
        try:
            entries = load_jsonl(path)
        except ValueError as exc:
            errors.append(str(exc))
            continue
        seen_in_file = {}
        for line_no, row in entries:
            loc = f"{rel}:{line_no}"
            row_id = row.get("id")
            if not isinstance(row_id, str) or not row_id.strip():
                errors.append(f"{loc}: missing or empty 'id'")
            else:
                if is_status and row_id in seen_in_file:
                    errors.append(f"{loc}: duplicate id '{row_id}' in STATUS.jsonl (first seen at {seen_in_file[row_id]})")
                seen_in_file[row_id] = loc

            status = row.get("status")
            allowed = VALID_STATUSES if is_status else (VALID_STATUSES | set(STATUS_ALIASES))
            if status not in allowed:
                errors.append(f"{loc}: unknown status {status!r}")

            piglet = row.get("piglet")
            if piglet is not None:
                if not isinstance(piglet, str):
                    errors.append(f"{loc}: 'piglet' must be a string or null")
                elif is_absolute_local_path(piglet):
                    errors.append(f"{loc}: 'piglet' must be repo-relative, not an absolute local path: {piglet!r}")

            evidence = row.get("evidence")
            if is_status and status == "ported" and (not isinstance(evidence, str) or not evidence.strip()):
                errors.append(f"{loc}: verified 'ported' row in STATUS.jsonl requires non-empty 'evidence'")
            if isinstance(evidence, str) and is_absolute_local_path(evidence, prose=True):
                errors.append(f"{loc}: 'evidence' contains an absolute local path: {evidence!r}")

    # Validate *.frontier.json
    for path in sorted(glob.glob(os.path.join(inv_dir, "*.frontier.json"))):
        rel = os.path.basename(path)
        try:
            with open(path, encoding="utf-8") as f:
                data = json.load(f)
        except (OSError, json.JSONDecodeError) as exc:
            errors.append(f"{rel}: invalid JSON: {exc}")
            continue
        if not isinstance(data, list):
            errors.append(f"{rel}: expected JSON array")
            continue
        for idx, child in enumerate(data):
            if not isinstance(child, dict) or not isinstance(child.get("path"), str) or not child["path"].strip():
                errors.append(f"{rel}[{idx}]: frontier entry must be an object with non-empty 'path'")
            elif is_absolute_local_path(child["path"]):
                errors.append(f"{rel}[{idx}]: frontier path must be repo-relative: {child['path']!r}")

    return errors


def summarize_inventory(inv_dir, label=None):
    """Compute counts and frontier state for one inventory directory."""
    status = collections.Counter()
    area = collections.Counter()
    nodes = []

    # Override precedence: base <node>.jsonl < port-*.jsonl (sorted) < STATUS.jsonl
    current = {}
    override_paths = sorted(glob.glob(os.path.join(inv_dir, "port-*.jsonl")))
    status_file = os.path.join(inv_dir, "STATUS.jsonl")
    if os.path.exists(status_file):
        override_paths.append(status_file)

    for path in override_paths:
        for _, row in load_jsonl(path):
            row_id = row.get("id")
            st = row.get("status")
            if row_id and st:
                current[row_id] = STATUS_ALIASES.get(st, st)

    for path in sorted(glob.glob(os.path.join(inv_dir, "*.jsonl"))):
        name = os.path.basename(path)
        if name.startswith("port-") or name == "STATUS.jsonl":
            continue
        rows = load_jsonl(path)
        nodes.append((name[:-6], len(rows)))
        for _, row in rows:
            effective = current.get(row.get("id"), row.get("status", "?"))
            status[effective] += 1
            area[row.get("area", "?")] += 1

    covered = {}
    covered_path = os.path.join(inv_dir, "COVERED.tsv")
    if os.path.exists(covered_path):
        with open(covered_path, encoding="utf-8") as f:
            for line in f:
                if line.strip():
                    child, _, how = line.rstrip("\n").partition("\t")
                    covered[child] = how

    open_children, deferred, waiting = [], [], []
    for path in sorted(glob.glob(os.path.join(inv_dir, "*.frontier.json"))):
        node = os.path.basename(path)[: -len(".frontier.json")]
        with open(path, encoding="utf-8") as f:
            children = json.load(f)
        for child in children:
            child_path = child["path"]
            how = covered.get(child_path)
            if how is None:
                open_children.append((node, child_path, child.get("size", "")))
            elif how.startswith("deferred:"):
                deferred.append((child_path, how[9:]))
            elif not os.path.exists(os.path.join(inv_dir, f"{how}.jsonl")):
                waiting.append((child_path, how))

    return {
        "label": label or os.path.basename(os.path.abspath(inv_dir)),
        "path": inv_dir,
        "total": sum(status.values()),
        "nodes": nodes,
        "status": dict(status),
        "area": dict(area),
        "unassigned": open_children,
        "in_flight": waiting,
        "deferred": deferred,
    }


def resolve_targets(args):
    """Resolve CLI arguments / HARNESS_PORT_ROOT into [(label, inv_dir), ...]."""
    targets = []
    if args.dirs:
        for d in args.dirs:
            if not os.path.isdir(d):
                raise FileNotFoundError(f"inventory directory not found: {d}")
            if os.path.isdir(os.path.join(d, "inventory")):
                inv = os.path.join(d, "inventory")
                label = os.path.basename(os.path.abspath(d))
            else:
                inv = d
                label = os.path.basename(os.path.abspath(d))
            targets.append((label, inv))
        return targets

    root = args.root or os.environ.get("HARNESS_PORT_ROOT")
    if not root:
        raise ValueError("pass one or more inventory directories, --root DIR, or set HARNESS_PORT_ROOT")
    if not os.path.isdir(root):
        raise FileNotFoundError(f"root directory not found: {root}")

    if args.ports:
        for port in args.ports:
            inv = os.path.join(root, port, "inventory")
            if not os.path.isdir(inv):
                raise FileNotFoundError(f"inventory directory not found: {inv}")
            targets.append((port, inv))
    else:
        for inv in sorted(glob.glob(os.path.join(root, "*", "inventory"))):
            if os.path.isdir(inv):
                targets.append((os.path.basename(os.path.dirname(inv)), inv))
    return targets


def format_report(summary):
    lines = [
        f"== {summary['label']}: {summary['total']} rows in {len(summary['nodes'])} nodes",
        "   status: " + ", ".join(
            f"{k} {v}" for k, v in sorted(summary["status"].items(), key=lambda kv: (-kv[1], kv[0]))
        ),
        "   area:   " + ", ".join(
            f"{k} {v}" for k, v in sorted(summary["area"].items(), key=lambda kv: (-kv[1], kv[0]))
        ),
        (
            f"   frontier: {len(summary['unassigned'])} unassigned, "
            f"{len(summary['in_flight'])} in flight, {len(summary['deferred'])} deferred"
        ),
    ]
    for node, child, size in summary["unassigned"]:
        lines.append(f"     UNASSIGNED [{node}] {child} ({size})")
    for child, how in summary["in_flight"]:
        lines.append(f"     in flight  {child} -> {how}")
    for child, why in summary["deferred"]:
        lines.append(f"     deferred   {child}: {why}")
    return "\n".join(lines)


def build_parser():
    p = argparse.ArgumentParser(
        prog="frontier.py",
        description="Count harness-port inventory rows, track recursive frontier progress, and validate schemas.",
        epilog=(
            "Environment:\n"
            "  HARNESS_PORT_ROOT   Default workspace root containing <port>/inventory/ directories.\n\n"
            "Exit codes:\n"
            "  0  Valid and no unassigned frontier remains (or --allow-frontier set)\n"
            "  1  Validation error(s) or unassigned frontier entries remain\n"
            "  2  CLI usage error or missing directory"
        ),
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    p.add_argument(
        "dirs",
        nargs="*",
        help="Inventory directory path(s) (either <inv> directly or a port dir containing inventory/).",
    )
    p.add_argument(
        "--root",
        help="Workspace root containing <port>/inventory/ subdirectories (overrides HARNESS_PORT_ROOT).",
    )
    p.add_argument(
        "--port",
        dest="ports",
        action="append",
        help="Port name under --root to inspect (repeatable; default: all).",
    )
    p.add_argument(
        "--validate",
        action="store_true",
        help="Validate row schemas, statuses, upstream paths, duplicate ids, and absolute local paths.",
    )
    p.add_argument(
        "--allow-frontier",
        action="store_true",
        help="Do not exit non-zero when unassigned frontier entries remain.",
    )
    p.add_argument(
        "--json",
        dest="as_json",
        action="store_true",
        help="Emit machine-readable JSON output.",
    )
    return p


def main(argv=None):
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        targets = resolve_targets(args)
    except (ValueError, FileNotFoundError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    if not targets:
        print("error: no inventory directories found", file=sys.stderr)
        return 2

    all_summaries = []
    all_errors = {}
    has_unassigned = False

    for label, inv_dir in targets:
        if args.validate:
            errs = validate_inventory_dir(inv_dir)
            if errs:
                all_errors[label] = errs
        try:
            summary = summarize_inventory(inv_dir, label=label)
        except (OSError, ValueError, json.JSONDecodeError) as exc:
            all_errors.setdefault(label, []).append(str(exc))
            continue
        all_summaries.append(summary)
        if summary["unassigned"]:
            has_unassigned = True

    if args.as_json:
        payload = {"inventories": all_summaries, "errors": all_errors}
        print(json.dumps(payload, indent=2))
    else:
        for summary in all_summaries:
            print(format_report(summary))
        for label, errs in all_errors.items():
            for err in errs:
                print(f"ERROR [{label}] {err}", file=sys.stderr)

    if all_errors:
        return 1
    if has_unassigned and not args.allow_frontier:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
