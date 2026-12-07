#!/usr/bin/env python3
"""Scrub and check recordings and staged trees for machine-local or private values.

Prevents leaking the recording machine's home path, host name, user name in
paths, or private provider/plugin names into committed evidence or source files.

Values to scrub or check are ALWAYS read from the environment or a local
file path at run time — never written into the repository.

Subcommands:
  scrub  Rewrite recordings in place (home path -> ~, host name -> HOSTNAME,
         standalone user name in paths -> USER, private names -> placeholders).
  check  Scan files/directories or the git staged tree (--staged) for any
         remaining machine-local or private values; exits 1 naming each file:line.

Exit codes:
  0  scrub succeeded, or check found zero matches
  1  check found one or more leaked values
  2  CLI usage error, missing path, or unreadable private-names file
"""
import argparse
import getpass
import os
import re
import socket
import subprocess
import sys


def load_private_names(path):
    """Load private names to scrub from a local text file.

    Format: one entry per non-empty, non-comment (#) line:
      - `secret_name`             -> replaced with `REDACTED`
      - `secret_name=PLACEHOLDER` -> replaced with `PLACEHOLDER`
      - `secret_name\\tPLACEHOLDER` -> replaced with `PLACEHOLDER`
    Returns a list of (literal, placeholder) tuples sorted longest-first.
    """
    if not path:
        return []
    entries = []
    with open(path, encoding="utf-8") as f:
        for raw in f:
            line = raw.strip()
            if not line or line.startswith("#"):
                continue
            if "\t" in line:
                needle, placeholder = line.split("\t", 1)
            elif "=" in line:
                needle, placeholder = line.split("=", 1)
            else:
                needle, placeholder = line, "REDACTED"
            needle = needle.strip()
            placeholder = placeholder.strip() or "REDACTED"
            if needle:
                entries.append((needle, placeholder))
    entries.sort(key=lambda pair: len(pair[0]), reverse=True)
    return entries


def resolve_runtime_values(home=None, hostname=None, user=None):
    """Read home path, host name(s), and user name from environment/runtime."""
    resolved_home = home if home is not None else os.environ.get("HOME") or os.path.expanduser("~")
    if resolved_home:
        resolved_home = resolved_home.rstrip("/")

    raw_host = hostname if hostname is not None else (
        os.environ.get("HOSTNAME") or socket.gethostname()
    )
    hosts = []
    if raw_host:
        hosts.append(raw_host)
        short = raw_host.split(".", 1)[0]
        if short and short != raw_host:
            hosts.append(short)
    hosts.sort(key=len, reverse=True)

    resolved_user = user if user is not None else (os.environ.get("USER") or getpass.getuser())
    return resolved_home, hosts, resolved_user


def build_rules(home, hosts, user, private_names):
    """Build ordered (label, compiled_regex, replacement) scrub/check rules."""
    rules = []
    if home and len(home) > 1:
        rules.append(("home-path", re.compile(re.escape(home)), "~"))
    if user:
        # Match user name where it stands alone as a path segment (e.g. /Users/<user>/ or /<user>/ or ~/<user>/)
        user_pat = re.compile(r"(?<=[/\\])" + re.escape(user) + r"(?=[/\\]|$)")
        rules.append(("user-in-path", user_pat, "USER"))
    for h in hosts:
        if len(h) >= 2:
            # Match hostname as a standalone token (avoid matching inside unrelated words)
            host_pat = re.compile(r"(?<![A-Za-z0-9_-])" + re.escape(h) + r"(?![A-Za-z0-9_-])")
            rules.append(("hostname", host_pat, "HOSTNAME"))
    for needle, placeholder in private_names:
        rules.append(("private-name", re.compile(re.escape(needle)), placeholder))
    return rules


def scrub_text(text, rules):
    """Apply all scrub rules to text. Returns (new_text, total_replacements)."""
    total = 0
    out = text
    for _, regex, repl in rules:
        out, n = regex.subn(repl, out)
        total += n
    return out, total


def check_text(text, rules, filename):
    """Scan text line-by-line for any rule match. Returns [(filename, line_no, label, match), ...]."""
    hits = []
    for line_no, line in enumerate(text.splitlines(), start=1):
        for label, regex, _ in rules:
            for m in regex.finditer(line):
                hits.append((filename, line_no, label, m.group(0)))
    return hits


def is_binary_bytes(sample):
    return b"\x00" in sample


def iter_files(paths):
    """Yield file paths from a mix of files and directories."""
    for p in paths:
        if os.path.isfile(p):
            yield p
        elif os.path.isdir(p):
            for dirpath, dirnames, filenames in os.walk(p):
                dirnames[:] = sorted(d for d in dirnames if d not in (".git", "node_modules"))
                for name in sorted(filenames):
                    yield os.path.join(dirpath, name)
        else:
            raise FileNotFoundError(f"path not found: {p}")


def git_staged_files(repo_root):
    """Return paths of added/copied/modified files in the git index."""
    res = subprocess.run(
        ["git", "-C", repo_root, "diff", "--cached", "--name-only", "--diff-filter=ACM", "-z"],
        check=True,
        capture_output=True,
    )
    raw = res.stdout.decode("utf-8", errors="replace")
    return [os.path.join(repo_root, rel) for rel in raw.split("\0") if rel]


def cmd_scrub(args, rules):
    if not args.paths:
        print("error: scrub requires at least one file or directory path", file=sys.stderr)
        return 2
    files_changed = 0
    total_subs = 0
    try:
        targets = list(iter_files(args.paths))
    except FileNotFoundError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    for path in targets:
        with open(path, "rb") as f:
            raw = f.read()
        if is_binary_bytes(raw[:4096]):
            continue
        try:
            text = raw.decode("utf-8")
        except UnicodeDecodeError:
            continue
        new_text, n = scrub_text(text, rules)
        if n > 0:
            files_changed += 1
            total_subs += n
            if not args.dry_run:
                with open(path, "w", encoding="utf-8") as f:
                    f.write(new_text)
            if args.verbose or args.dry_run:
                print(f"scrubbed {path}: {n} replacement(s)")

    mode = "would scrub" if args.dry_run else "scrubbed"
    print(f"{mode} {total_subs} occurrence(s) across {files_changed} file(s)")
    return 0


def cmd_check(args, rules):
    targets = []
    if args.staged:
        repo = args.repo or os.getcwd()
        try:
            targets.extend(git_staged_files(repo))
        except (OSError, subprocess.CalledProcessError) as exc:
            print(f"error: failed to list git staged files in {repo}: {exc}", file=sys.stderr)
            return 2
    if args.paths:
        try:
            targets.extend(iter_files(args.paths))
        except FileNotFoundError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 2

    if not targets and not args.staged:
        print("error: check requires --staged and/or one or more file/directory paths", file=sys.stderr)
        return 2

    hits = []
    for path in targets:
        if not os.path.isfile(path):
            continue
        with open(path, "rb") as f:
            raw = f.read()
        if is_binary_bytes(raw[:4096]):
            continue
        try:
            text = raw.decode("utf-8")
        except UnicodeDecodeError:
            continue
        hits.extend(check_text(text, rules, path))

    if hits:
        for filename, line_no, label, matched in hits:
            print(f"{filename}:{line_no}: leaked {label} ({matched!r})", file=sys.stderr)
        print(f"FAIL: {len(hits)} leaked value(s) found", file=sys.stderr)
        return 1

    print(f"ok: checked {len(targets)} file(s), 0 leaks found")
    return 0


def add_common_options(p):
    p.add_argument(
        "--private-names",
        default=os.environ.get("HARNESS_PORT_PRIVATE_NAMES"),
        help="File listing private names to scrub/reject (one per line, optional =PLACEHOLDER; env: HARNESS_PORT_PRIVATE_NAMES).",
    )
    p.add_argument(
        "--home",
        default=None,
        help="Override HOME value to scrub/check (default: $HOME at runtime).",
    )
    p.add_argument(
        "--hostname",
        default=None,
        help="Override hostname to scrub/check (default: $HOSTNAME or socket.gethostname()).",
    )
    p.add_argument(
        "--user",
        default=None,
        help="Override username for path-segment scrubbing/checking (default: $USER).",
    )


def build_parser():
    p = argparse.ArgumentParser(
        prog="scrub.py",
        description="Scrub recordings in place and check staged trees for machine-local or private values.",
        epilog=(
            "Environment:\n"
            "  HOME, HOSTNAME, USER          Runtime values scrubbed/checked (never hardcoded).\n"
            "  HARNESS_PORT_PRIVATE_NAMES    Optional default path for --private-names.\n\n"
            "Exit codes:\n"
            "  0  scrub succeeded, or check found 0 leaks\n"
            "  1  check found one or more leaked values\n"
            "  2  CLI usage error or missing file/directory"
        ),
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    sub = p.add_subparsers(dest="command", required=True)

    p_scrub = sub.add_parser("scrub", help="Rewrite recording files in place to remove machine/private values.")
    add_common_options(p_scrub)
    p_scrub.add_argument("--dry-run", action="store_true", help="Report what would be scrubbed without editing files.")
    p_scrub.add_argument("--verbose", action="store_true", help="Print every modified file.")
    p_scrub.add_argument("paths", nargs="+", help="Recording file(s) or directory(ies) to scrub in place.")

    p_check = sub.add_parser("check", help="Scan staged tree and/or paths for leaked machine/private values.")
    add_common_options(p_check)
    p_check.add_argument("--staged", action="store_true", help="Scan all files currently staged in git.")
    p_check.add_argument("--repo", help="Git repository root for --staged (default: current directory).")
    p_check.add_argument("paths", nargs="*", help="Additional file(s) or directory(ies) to scan.")

    return p


def main(argv=None):
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        private_names = load_private_names(args.private_names)
    except OSError as exc:
        print(f"error: failed to read --private-names file: {exc}", file=sys.stderr)
        return 2

    home, hosts, user = resolve_runtime_values(
        home=args.home, hostname=args.hostname, user=args.user
    )
    rules = build_rules(home, hosts, user, private_names)

    if args.command == "scrub":
        return cmd_scrub(args, rules)
    return cmd_check(args, rules)


if __name__ == "__main__":
    sys.exit(main())
