#!/usr/bin/env python3
"""Record the same interactive scenarios from an upstream harness and its piglet.

Drives each app inside a fixed-size tmux session, waits for the ready regex
before sending keys, and writes plain text (.txt), SGR ANSI (.ansi), cursor
position (.cursor), and terminal title (.meta) per scenario.

Platform support: macOS and Linux (requires Python 3 stdlib and tmux). Not
supported on native Windows.

Exit codes:
  0  all requested scenarios captured and settled
  1  one or more scenarios failed to reach ready or did not settle
  2  CLI usage, invalid spec, or missing tmux
"""
import argparse
import getpass
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import time


DEFAULT_COLS = 120
DEFAULT_ROWS = 40
DEFAULT_READY_TIMEOUT = 20.0
VALID_STEP_KINDS = frozenset({"keys", "type", "idle"})


def default_path(real_home):
    """Build a sane, machine-independent PATH using the current PATH or POSIX defaults."""
    env_path = os.environ.get("PATH")
    if env_path:
        return env_path
    return ":".join([
        os.path.join(real_home, ".local", "bin"),
        "/usr/local/bin",
        "/usr/bin",
        "/bin",
    ])


def load_spec(path):
    """Load and validate a parity recording spec JSON file."""
    with open(path, encoding="utf-8") as f:
        spec = json.load(f)
    validate_spec(spec)
    return spec


def validate_spec(spec):
    """Validate spec structure; raises ValueError with a clear message on error."""
    if not isinstance(spec, dict):
        raise ValueError("spec must be a JSON object")
    if "apps" not in spec or not isinstance(spec["apps"], dict) or not spec["apps"]:
        raise ValueError("spec must define a non-empty 'apps' object")
    if "scenarios" not in spec or not isinstance(spec["scenarios"], dict) or not spec["scenarios"]:
        raise ValueError("spec must define a non-empty 'scenarios' object")

    for app_name, conf in spec["apps"].items():
        if not isinstance(conf, dict):
            raise ValueError(f"app {app_name!r} must be an object")
        cmd = conf.get("cmd")
        if not isinstance(cmd, list) or not cmd or not all(isinstance(x, str) and x for x in cmd):
            raise ValueError(f"app {app_name!r}: 'cmd' must be a non-empty list of strings")
        home_mode = conf.get("home", "isolated")
        if home_mode not in ("isolated", "real"):
            raise ValueError(f"app {app_name!r}: 'home' must be 'isolated' or 'real', got {home_mode!r}")
        env = conf.get("env")
        if env is not None and not isinstance(env, dict):
            raise ValueError(f"app {app_name!r}: 'env' must be an object")
        seed = conf.get("seed")
        if seed is not None and not isinstance(seed, dict):
            raise ValueError(f"app {app_name!r}: 'seed' must be an object")

    for sc_name, steps in spec["scenarios"].items():
        if not isinstance(steps, list):
            raise ValueError(f"scenario {sc_name!r}: must be a list of steps")
        for idx, step in enumerate(steps):
            if not isinstance(step, list) or len(step) != 3:
                raise ValueError(f"scenario {sc_name!r}[{idx}]: step must be [kind, arg, seconds]")
            kind, arg, secs = step
            if kind not in VALID_STEP_KINDS:
                raise ValueError(
                    f"scenario {sc_name!r}[{idx}]: unknown step kind {kind!r} (expected one of {sorted(VALID_STEP_KINDS)})"
                )
            if kind == "keys" and (not isinstance(arg, list) or not all(isinstance(k, str) for k in arg)):
                raise ValueError(f"scenario {sc_name!r}[{idx}]: 'keys' arg must be a list of strings")
            if kind == "type" and not isinstance(arg, str):
                raise ValueError(f"scenario {sc_name!r}[{idx}]: 'type' arg must be a string")
            if not isinstance(secs, (int, float)) or secs < 0:
                raise ValueError(f"scenario {sc_name!r}[{idx}]: timeout/settle seconds must be >= 0")

    ready = spec.get("ready")
    if ready is not None:
        if not isinstance(ready, str):
            raise ValueError("spec 'ready' must be a regex string")
        try:
            re.compile(ready)
        except re.error as exc:
            raise ValueError(f"spec 'ready' is not a valid regex: {exc}") from exc


def tmux(*args, check=True):
    return subprocess.run(["tmux", *args], check=check, capture_output=True, text=True)


def pane(sess, ansi=False, history=False):
    args = ["capture-pane", "-p", "-t", sess]
    if ansi:
        args.insert(1, "-e")
    if history:
        args[1:1] = ["-S", "-400"]
    return tmux(*args).stdout


def busy(screen):
    """True when Braille spinner frames are visible on screen."""
    return any("\u2800" <= ch <= "\u28ff" for ch in screen)


def wait_idle(sess, timeout):
    deadline = time.time() + timeout
    last, same = None, 0
    time.sleep(2.0)
    while time.time() < deadline:
        cur = pane(sess)
        if cur == last and not busy(cur):
            same += 1
            if same >= 3:
                return True
        else:
            same = 0
        last = cur
        time.sleep(1.0)
    return False


def expand_seed_path(raw_path):
    return os.path.expanduser(os.path.expandvars(raw_path))


def prepare_home(out_dir, app, conf, real_home):
    if conf.get("home", "isolated") == "real":
        return real_home
    home = os.path.join(out_dir, "home-" + app)
    shutil.rmtree(home, ignore_errors=True)
    os.makedirs(home, exist_ok=True)
    for rel, content in conf.get("seed", {}).items():
        dst = os.path.join(home, rel)
        parent = os.path.dirname(dst)
        if parent:
            os.makedirs(parent, exist_ok=True)
        if isinstance(content, dict):
            src = expand_seed_path(content["copy"])
            if os.path.isdir(src):
                shutil.copytree(src, dst, dirs_exist_ok=True)
            elif os.path.exists(src):
                shutil.copy2(src, dst)
        else:
            with open(dst, "w", encoding="utf-8") as f:
                f.write(content)
    return home


def build_command(conf, home, real_home):
    env = {
        "HOME": home,
        "PATH": default_path(real_home),
        "TERM": "xterm-256color",
        "COLORTERM": "truecolor",
        "LANG": os.environ.get("LANG", "en_US.UTF-8"),
        "USER": os.environ.get("USER") or getpass.getuser(),
        "SHELL": "/bin/sh",
    }
    for k, v in conf.get("env", {}).items():
        env[k] = os.path.expandvars(str(v))
    env_parts = [f"{k}={shlex.quote(str(v))}" for k, v in env.items()]
    cmd_parts = [shlex.quote(os.path.expandvars(part)) for part in conf["cmd"]]
    return "env -i " + " ".join(env_parts) + " " + " ".join(cmd_parts)


def run_scenario(spec, out_dir, app, name, real_home, ready_timeout=DEFAULT_READY_TIMEOUT):
    conf = spec["apps"][app]
    home = prepare_home(out_dir, app, conf, real_home)
    work = os.path.join(out_dir, "work")
    shutil.rmtree(work, ignore_errors=True)
    os.makedirs(work, exist_ok=True)
    for rel, content in spec.get("workfiles", {}).items():
        dst = os.path.join(work, rel)
        parent = os.path.dirname(dst)
        if parent:
            os.makedirs(parent, exist_ok=True)
        with open(dst, "w", encoding="utf-8") as f:
            f.write(content)

    cmd = build_command(conf, home, real_home)
    sess = f"hp_{app}_{name}_{os.getpid()}"
    tmux(
        "new-session",
        "-d",
        "-s",
        sess,
        "-x",
        str(spec.get("cols", DEFAULT_COLS)),
        "-y",
        str(spec.get("rows", DEFAULT_ROWS)),
        "-c",
        work,
        cmd,
    )
    ready_ok = False
    settled = True
    try:
        ready_pat = spec.get("ready")
        if ready_pat:
            ready_re = re.compile(ready_pat)
            deadline = time.time() + float(spec.get("ready_timeout", ready_timeout))
            while time.time() < deadline:
                time.sleep(0.4)
                if ready_re.search(pane(sess)):
                    ready_ok = True
                    break
        else:
            ready_ok = True
        time.sleep(1.2)
        for kind, arg, secs in spec["scenarios"][name]:
            if kind == "keys":
                tmux("send-keys", "-t", sess, *arg)
                time.sleep(secs)
            elif kind == "type":
                tmux("send-keys", "-t", sess, "-l", arg)
                time.sleep(secs)
            elif kind == "idle":
                settled = wait_idle(sess, secs) and settled
        cap_dir = os.path.join(out_dir, "cap", app)
        os.makedirs(cap_dir, exist_ok=True)
        cursor = tmux("display-message", "-p", "-t", sess, "#{cursor_x},#{cursor_y}").stdout.strip()
        meta = tmux("display-message", "-p", "-t", sess, "title=#{pane_title} cursor=#{cursor_x},#{cursor_y}").stdout.strip()
        outputs = (
            (".txt", pane(sess, history=True)),
            (".ansi", pane(sess, ansi=True, history=True)),
            (".cursor", cursor + "\n"),
            (".meta", meta + "\n"),
        )
        for ext, text in outputs:
            with open(os.path.join(cap_dir, name + ext), "w", encoding="utf-8") as f:
                f.write(text)
    finally:
        tmux("kill-session", "-t", sess, check=False)
    return ready_ok, settled


def build_parser():
    p = argparse.ArgumentParser(
        prog="parity.py",
        description="Record interactive tmux scenarios for an upstream harness and its piglet from a spec JSON file.",
        epilog=(
            "Environment:\n"
            "  HARNESS_PORT_OUT   Default output directory when --out and spec['out'] are omitted.\n"
            "  HOME, PATH, LANG, USER  Used to construct the minimal env -i environment.\n\n"
            "Exit codes:\n"
            "  0  All scenarios reached ready and settled\n"
            "  1  One or more scenarios timed out waiting for ready or did not settle\n"
            "  2  Invalid spec, unknown app/scenario, or tmux not found"
        ),
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    p.add_argument("spec", help="Path to the JSON recording specification.")
    p.add_argument("--out", help="Output directory (overrides spec['out'] and HARNESS_PORT_OUT).")
    p.add_argument(
        "--app",
        dest="apps",
        action="append",
        help="App name from spec['apps'] to record (repeatable; default: all).",
    )
    p.add_argument(
        "--ready-timeout",
        type=float,
        default=DEFAULT_READY_TIMEOUT,
        help=f"Seconds to wait for spec['ready'] before sending keys (default: {DEFAULT_READY_TIMEOUT}).",
    )
    p.add_argument(
        "--validate-only",
        action="store_true",
        help="Validate the spec JSON and exit without running tmux.",
    )
    p.add_argument("scenarios", nargs="*", help="Scenario name(s) from spec['scenarios'] (default: all).")
    return p


def main(argv=None):
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        spec = load_spec(args.spec)
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    apps = args.apps or list(spec["apps"])
    for app in apps:
        if app not in spec["apps"]:
            print(f"error: unknown app {app!r} (available: {', '.join(spec['apps'])})", file=sys.stderr)
            return 2

    scenarios = args.scenarios or list(spec["scenarios"])
    for name in scenarios:
        if name not in spec["scenarios"]:
            print(f"error: unknown scenario {name!r} (available: {', '.join(spec['scenarios'])})", file=sys.stderr)
            return 2

    if args.validate_only:
        print(f"valid spec: {len(apps)} app(s), {len(scenarios)} scenario(s)")
        return 0

    out_dir = args.out or spec.get("out") or os.environ.get("HARNESS_PORT_OUT")
    if not out_dir:
        print("error: set --out, spec['out'], or HARNESS_PORT_OUT", file=sys.stderr)
        return 2
    out_dir = os.path.expanduser(os.path.expandvars(out_dir))

    if shutil.which("tmux") is None:
        print("error: tmux is required for live recording (macOS/Linux only)", file=sys.stderr)
        return 2

    real_home = os.path.expanduser("~")
    failed = False
    for app in apps:
        for name in scenarios:
            ready_ok, settled = run_scenario(
                spec, out_dir, app, name, real_home, ready_timeout=args.ready_timeout
            )
            notes = []
            if not ready_ok:
                notes.append("ready timeout")
                failed = True
            if not settled:
                notes.append("did not settle")
                failed = True
            suffix = f" ({', '.join(notes)})" if notes else ""
            print(f"captured {app}/{name}{suffix}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
