#!/bin/sh
# Equal-state tmux recorder for an upstream harness and its piglet.
#
# Records both programs with the user's real HOME, the same working directory,
# and the same terminal size, while protecting the user's real state:
#   - The piglet NEVER runs against the real PiG agent directory; it receives a
#     throwaway copy via PIG_CODING_AGENT_DIR and PI_CODING_AGENT_DIR.
#   - When --upstream-state is given, both programs can be isolated from writes
#     to upstream's state directory (copying it to a throwaway dir and pointing
#     --upstream-state-env at the copy), AND the original directory is hashed
#     before and after the run.
#   - Both the real PiG agent directory and the real upstream state directory
#     are SHA-256 checksummed before and after the run; any mutation exits 3.
#
# Platform support: macOS and Linux (POSIX sh, python3 stdlib, tmux).
# Not supported on native Windows.

set -eu

usage() {
  cat <<'EOF'
Usage: real_home.sh [options] --out DIR --upstream CMD --piglet CMD [-- KEY...]

Record an upstream harness and its piglet under equal state (real HOME, same
cwd, same terminal dimensions) without letting either mutate the user's real
agent or upstream state directories.

Required options:
  --out DIR                  Output directory for captures
  --upstream CMD             Upstream command string (quote if it has args)
  --piglet CMD               Piglet command string (quote if it has args)

State & isolation options:
  --pig-agent-dir DIR        Real PiG agent dir to copy for the piglet
                             (default: $PIG_CODING_AGENT_DIR or $HOME/.pig/agent)
  --upstream-state DIR       Real upstream state dir to checksum and optionally copy
  --upstream-state-env VAR   Env var pointing upstream/piglet at the throwaway
                             copy of --upstream-state (e.g. OPENCODE_CONFIG_DIR)
  --cwd DIR                  Working directory for both runs (default: $PWD)
  --cols N                   Terminal columns (default: 122)
  --rows N                   Terminal rows (default: 40)
  --ready REGEX              Wait for regex on screen before sending keys
  --ready-timeout SECS       Seconds to wait for --ready / settle (default: 90)
  --verify-only              Verify safety guards and checksum helpers without tmux
  -h, --help                 Show this help and exit

Environment:
  PIG_CODING_AGENT_DIR       Refused if --piglet would run against it directly;
                             used as default source for --pig-agent-dir when set.
  HOME, PATH, LANG, USER     Passed into the clean env -i tmux command.

Outputs (written under --out):
  upstream.startup.txt, piglet.startup.txt
  upstream.txt, piglet.txt
  upstream.ansi, piglet.ansi
  upstream.meta, piglet.meta  (title=... cursor=x,y)

Exit codes:
  0  Captures recorded and all real state directories are byte-identical
  1  Recording failed or ready/settle check failed
  2  CLI usage error, missing dependency, or unsafe configuration (e.g. running
     the piglet against the real agent directory)
  3  Real agent directory or real upstream state directory changed during run
EOF
}

OUT=""
UP=""
PG=""
CWD="$PWD"
COLS="122"
ROWS="40"
READY=""
READY_TIMEOUT="90"
PIG_AGENT_SRC="${PIG_CODING_AGENT_DIR:-$HOME/.pig/agent}"
UPSTREAM_STATE_SRC=""
UPSTREAM_STATE_ENV=""
VERIFY_ONLY="0"

while [ $# -gt 0 ]; do
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --out)
      OUT="${2:?--out requires a value}"; shift 2 ;;
    --upstream)
      UP="${2:?--upstream requires a value}"; shift 2 ;;
    --piglet)
      PG="${2:?--piglet requires a value}"; shift 2 ;;
    --pig-agent-dir)
      PIG_AGENT_SRC="${2:?--pig-agent-dir requires a value}"; shift 2 ;;
    --upstream-state)
      UPSTREAM_STATE_SRC="${2:?--upstream-state requires a value}"; shift 2 ;;
    --upstream-state-env)
      UPSTREAM_STATE_ENV="${2:?--upstream-state-env requires a value}"; shift 2 ;;
    --cwd)
      CWD="${2:?--cwd requires a value}"; shift 2 ;;
    --cols)
      COLS="${2:?--cols requires a value}"; shift 2 ;;
    --rows)
      ROWS="${2:?--rows requires a value}"; shift 2 ;;
    --ready)
      READY="${2:?--ready requires a value}"; shift 2 ;;
    --ready-timeout)
      READY_TIMEOUT="${2:?--ready-timeout requires a value}"; shift 2 ;;
    --verify-only)
      VERIFY_ONLY="1"; shift ;;
    --)
      shift; break ;;
    -*)
      echo "error: unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
    *)
      break ;;
  esac
done

if [ -z "$OUT" ] || [ -z "$UP" ] || [ -z "$PG" ]; then
  echo "error: --out, --upstream, and --piglet are required" >&2
  usage >&2
  exit 2
fi

if ! command -v python3 >/dev/null 2>&1; then
  echo "error: python3 is required for checksum verification and safe directory copying" >&2
  exit 2
fi

if [ "$VERIFY_ONLY" = "0" ] && ! command -v tmux >/dev/null 2>&1; then
  echo "error: tmux is required for live recording (macOS/Linux only)" >&2
  exit 2
fi

# Refuse if the piglet command explicitly overrides PIG_CODING_AGENT_DIR or PI_CODING_AGENT_DIR
# to point at the real agent directory.
check_piglet_safety() {
  python3 - "$PG" "$PIG_AGENT_SRC" "$HOME" <<'PY'
import os, re, sys

pg_cmd, real_agent, home = sys.argv[1], sys.argv[2], sys.argv[3]
candidates = {os.path.realpath(os.path.expanduser(real_agent))}
default_agent = os.path.join(home, ".pig", "agent")
candidates.add(os.path.realpath(default_agent))

for m in re.finditer(r"(?:PIG|PI)_CODING_AGENT_DIR=([^\s'\"]+|'[^']*'|\"[^\"]*\")", pg_cmd):
    val = m.group(1).strip("'\"")
    resolved = os.path.realpath(os.path.expanduser(os.path.expandvars(val)))
    if resolved in candidates:
        print(
            f"error: refusing to run piglet against real agent directory: {resolved}",
            file=sys.stderr,
        )
        sys.exit(2)
PY
}

# Compute a deterministic SHA-256 manifest of a directory tree (files + symlinks).
dir_checksum() {
  python3 - "$1" <<'PY'
import hashlib, os, sys

root = sys.argv[1]
if not os.path.exists(root):
    print("ABSENT")
    sys.exit(0)

h = hashlib.sha256()
for dirpath, dirnames, filenames in os.walk(root, followlinks=False):
    dirnames.sort()
    filenames.sort()
    rel_dir = os.path.relpath(dirpath, root)
    h.update(f"D:{rel_dir}\n".encode("utf-8"))
    for name in filenames:
        full = os.path.join(dirpath, name)
        rel = os.path.relpath(full, root)
        if os.path.islink(full):
            h.update(f"L:{rel}->{os.readlink(full)}\n".encode("utf-8"))
        elif os.path.isfile(full):
            fh = hashlib.sha256()
            try:
                with open(full, "rb") as f:
                    for chunk in iter(lambda: f.read(65536), b""):
                        fh.update(chunk)
            except OSError as exc:
                h.update(f"E:{rel}:{exc}\n".encode("utf-8"))
                continue
            h.update(f"F:{rel}:{fh.hexdigest()}\n".encode("utf-8"))
print(h.hexdigest())
PY
}

# Copy the real PiG agent directory into a throwaway directory, excluding large/transient state.
copy_agent_dir() {
  python3 - "$1" "$2" <<'PY'
import fnmatch, os, shutil, sys

src, dst = sys.argv[1], sys.argv[2]
EXCLUDE_DIRS = {
    "sessions", "crash-output", "npm", "web-search-cache", "git",
}
EXCLUDE_FILES = {"*.log", "crashes.json", "settings.json.bak-*"}

os.makedirs(dst, exist_ok=True)
if not os.path.isdir(src):
    sys.exit(0)

for dirpath, dirnames, filenames in os.walk(src, followlinks=False):
    rel = os.path.relpath(dirpath, src)
    dirnames[:] = [d for d in dirnames if d not in EXCLUDE_DIRS]
    target_dir = dst if rel == "." else os.path.join(dst, rel)
    os.makedirs(target_dir, exist_ok=True)
    for name in filenames:
        if any(fnmatch.fnmatch(name, pat) for pat in EXCLUDE_FILES):
            continue
        s = os.path.join(dirpath, name)
        d = os.path.join(target_dir, name)
        if os.path.islink(s):
            os.symlink(os.readlink(s), d)
        elif os.path.isfile(s):
            shutil.copy2(s, d)
PY
}

# Copy upstream state directory verbatim to a throwaway directory.
copy_tree() {
  python3 - "$1" "$2" <<'PY'
import os, shutil, sys

src, dst = sys.argv[1], sys.argv[2]
if os.path.isdir(src):
    shutil.copytree(src, dst, symlinks=True, dirs_exist_ok=True)
elif os.path.isfile(src):
    os.makedirs(os.path.dirname(dst), exist_ok=True)
    shutil.copy2(src, dst)
PY
}

check_piglet_safety

mkdir -p "$OUT"
SCRATCH=$(mktemp -d "${TMPDIR:-/tmp}/realhome.XXXXXX")
chmod 700 "$SCRATCH"
trap 'rm -rf "$SCRATCH"' EXIT INT TERM

AGENT_COPY="$SCRATCH/pig-agent"
mkdir -p "$AGENT_COPY"
chmod 700 "$AGENT_COPY"

# Ensure the throwaway copy is never the same realpath as the source.
REAL_AGENT_PATH=$(python3 -c 'import os,sys; print(os.path.realpath(os.path.expanduser(sys.argv[1])))' "$PIG_AGENT_SRC")
COPY_AGENT_PATH=$(python3 -c 'import os,sys; print(os.path.realpath(sys.argv[1]))' "$AGENT_COPY")
if [ "$REAL_AGENT_PATH" = "$COPY_AGENT_PATH" ]; then
  echo "error: refusing to run piglet against real agent directory: $REAL_AGENT_PATH" >&2
  exit 2
fi

PIG_AGENT_BEFORE=$(dir_checksum "$PIG_AGENT_SRC")
UPSTREAM_STATE_BEFORE=""
UPSTREAM_COPY=""
if [ -n "$UPSTREAM_STATE_SRC" ]; then
  UPSTREAM_STATE_BEFORE=$(dir_checksum "$UPSTREAM_STATE_SRC")
  UPSTREAM_COPY="$SCRATCH/upstream-state"
  copy_tree "$UPSTREAM_STATE_SRC" "$UPSTREAM_COPY"
fi

copy_agent_dir "$PIG_AGENT_SRC" "$AGENT_COPY"

if [ "$VERIFY_ONLY" = "1" ]; then
  PIG_AGENT_AFTER=$(dir_checksum "$PIG_AGENT_SRC")
  if [ "$PIG_AGENT_BEFORE" != "$PIG_AGENT_AFTER" ]; then
    echo "error: real PiG agent directory changed during verify-only check" >&2
    exit 3
  fi
  if [ -n "$UPSTREAM_STATE_SRC" ]; then
    UPSTREAM_STATE_AFTER=$(dir_checksum "$UPSTREAM_STATE_SRC")
    if [ "$UPSTREAM_STATE_BEFORE" != "$UPSTREAM_STATE_AFTER" ]; then
      echo "error: real upstream state directory changed during verify-only check" >&2
      exit 3
    fi
  fi
  echo "ok: agent_copy=$AGENT_COPY pig_agent_sha256=$PIG_AGENT_BEFORE"
  exit 0
fi

DEFAULT_PATH="${PATH:-$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin}"
BASE_ENV="HOME=$HOME PATH=$DEFAULT_PATH TERM=xterm-256color COLORTERM=truecolor LANG=${LANG:-en_US.UTF-8} USER=${USER:-$(id -un)} SHELL=/bin/sh"
if [ -n "$UPSTREAM_STATE_ENV" ] && [ -n "$UPSTREAM_COPY" ]; then
  BASE_ENV="$BASE_ENV $UPSTREAM_STATE_ENV=$UPSTREAM_COPY"
fi

settle() {
  # session, max_seconds: wait until two captures 1s apart are equal and non-empty
  s="$1"; max_s="$2"
  prev=""; i=0
  while [ "$i" -lt "$max_s" ]; do
    sleep 1
    cur=$(tmux capture-pane -p -t "$s" 2>/dev/null || true)
    if [ -n "$(printf '%s' "$cur" | tr -d '[:space:]')" ]; then
      if [ -n "$READY" ]; then
        if printf '%s' "$cur" | python3 -c 'import re,sys; sys.exit(0 if re.search(sys.argv[1], sys.stdin.read()) else 1)' "$READY"; then
          if [ "$prev" = "$cur" ]; then
            return 0
          fi
        fi
      elif [ "$prev" = "$cur" ]; then
        return 0
      fi
    fi
    prev="$cur"
    i=$((i + 1))
  done
  return 1
}

run_one() {
  label="$1"; extra_env="$2"; cmd="$3"; shift 3
  sess="realhome_${label}_$$"
  tmux kill-session -t "$sess" 2>/dev/null || true
  tmux new-session -d -s "$sess" -x "$COLS" -y "$ROWS" -c "$CWD" "env -i $BASE_ENV $extra_env $cmd; echo EXIT=\$?; sleep 60"
  sleep 2
  settle "$sess" "$READY_TIMEOUT" || true
  tmux capture-pane -p -t "$sess" > "$OUT/$label.startup.txt"
  for k in "$@"; do
    tmux send-keys -t "$sess" "$k"
    sleep 0.4
  done
  if [ $# -gt 0 ]; then
    settle "$sess" 15 || true
  fi
  tmux capture-pane -p -t "$sess" > "$OUT/$label.txt"
  tmux capture-pane -p -e -t "$sess" > "$OUT/$label.ansi"
  tmux display-message -p -t "$sess" 'title=#{pane_title} cursor=#{cursor_x},#{cursor_y}' > "$OUT/$label.meta"
  tmux kill-session -t "$sess" 2>/dev/null || true
}

run_one upstream "" "$UP" "$@" &
PID_UP=$!
run_one piglet "PIG_CODING_AGENT_DIR=$AGENT_COPY PI_CODING_AGENT_DIR=$AGENT_COPY" "$PG" "$@" &
PID_PG=$!

STATUS=0
wait "$PID_UP" || STATUS=1
wait "$PID_PG" || STATUS=1

# Verify real directories are byte-identical after the run.
PIG_AGENT_AFTER=$(dir_checksum "$PIG_AGENT_SRC")
if [ "$PIG_AGENT_BEFORE" != "$PIG_AGENT_AFTER" ]; then
  echo "error: real PiG agent directory changed during recording ($PIG_AGENT_SRC)" >&2
  exit 3
fi
if [ -n "$UPSTREAM_STATE_SRC" ]; then
  UPSTREAM_STATE_AFTER=$(dir_checksum "$UPSTREAM_STATE_SRC")
  if [ "$UPSTREAM_STATE_BEFORE" != "$UPSTREAM_STATE_AFTER" ]; then
    echo "error: real upstream state directory changed during recording ($UPSTREAM_STATE_SRC)" >&2
    exit 3
  fi
fi

for n in upstream piglet; do
  if [ -f "$OUT/$n.meta" ] && [ -f "$OUT/$n.txt" ]; then
    echo "== $n $(cat "$OUT/$n.meta")"
    grep -n -v '^[[:space:]]*$' "$OUT/$n.txt" | cut -c1-124 || true
  fi
done

exit "$STATUS"
