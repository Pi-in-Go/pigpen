#!/usr/bin/env python3
"""Unit tests for the pigpen-harness-port Skill tools (no tmux required).

Covers:
  - frontier.py: row validation (unknown statuses, missing upstream, duplicate
    ids, absolute local paths), frontier counting, status override order
    (node < port-*.jsonl < STATUS.jsonl), exit codes, and --help.
  - parity.py: spec parsing and validation, --validate-only, --help.
  - real_home.sh: refusing to run a piglet against the real agent directory,
    SHA-256 unchanged-originals verification (--verify-only), and --help.
  - verify.py: declarative assertions over .txt, .ansi, .cursor, .meta,
    failure reporting, and --help.
  - scrub.py: in-place scrubbing of home path, host name, standalone user name
    in paths, and private-names file; check mode over files and git --staged
    (naming file:line and exiting non-zero on leaks); and --help.
"""
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

SCRIPTS_DIR = os.path.abspath(
    os.path.join(
        os.path.dirname(__file__),
        "..",
        "skills",
        "pigpen-harness-port",
        "scripts",
    )
)

FRONTIER = os.path.join(SCRIPTS_DIR, "frontier.py")
PARITY = os.path.join(SCRIPTS_DIR, "parity.py")
REAL_HOME = os.path.join(SCRIPTS_DIR, "real_home.sh")
VERIFY = os.path.join(SCRIPTS_DIR, "verify.py")
SCRUB = os.path.join(SCRIPTS_DIR, "scrub.py")


def run_cmd(cmd, cwd=None, env=None):
    return subprocess.run(cmd, cwd=cwd, env=env, capture_output=True, text=True)


def write_file(path, content):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        f.write(content)


class HelpFlagsTest(unittest.TestCase):
    def test_all_tools_support_help(self):
        for cmd in (
            [sys.executable, FRONTIER, "--help"],
            [sys.executable, PARITY, "--help"],
            ["sh", REAL_HOME, "--help"],
            [sys.executable, VERIFY, "--help"],
            [sys.executable, SCRUB, "--help"],
        ):
            res = run_cmd(cmd)
            self.assertEqual(res.returncode, 0, f"{cmd} failed: {res.stderr}")
            self.assertIn("usage:", res.stdout.lower())


class FrontierTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="hp-frontier-")

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def _base_rows(self):
        return [
            {
                "id": "root:ui:status-bar",
                "area": "ui",
                "kind": "widget",
                "title": "Status bar",
                "upstream": "src/ui/status.ts:10",
                "status": "missing",
                "piglet": None,
                "differs": "absent",
                "observe": "start app",
            },
            {
                "id": "root:ux:help",
                "area": "ux",
                "kind": "command",
                "title": "/help popup",
                "upstream": "src/ux/help.ts:20",
                "status": "missing",
                "piglet": None,
                "differs": "absent",
                "observe": "type /help",
            },
            {
                "id": "root:backend:cfg",
                "area": "backend",
                "kind": "config",
                "title": "config loader",
                "upstream": "src/cfg/load.ts:5",
                "status": "partial",
                "piglet": "piglets/pig-moth/cfg.go:12",
                "differs": "missing override",
                "observe": "create .moth.yaml",
            },
        ]

    def test_override_order_and_frontier_counts(self):
        inv = os.path.join(self.tmp, "inventory")
        write_file(
            os.path.join(inv, "root.jsonl"),
            "\n".join(json.dumps(r) for r in self._base_rows()) + "\n",
        )
        write_file(
            os.path.join(inv, "root.frontier.json"),
            json.dumps([
                {"path": "src/dialogs", "size": "5 files"},
                {"path": "src/plugins", "size": "3 files"},
                {"path": "src/legacy", "size": "1 file"},
            ]),
        )
        # port claim says both status-bar and help are ported; STATUS demotes help to partial
        write_file(
            os.path.join(inv, "port-Alpha.jsonl"),
            "\n".join([
                json.dumps({"id": "root:ui:status-bar", "status": "closed", "piglet": "piglets/pig-moth/ui.go:9", "evidence": "cap/startup.txt:1"}),
                json.dumps({"id": "root:ux:help", "status": "ported", "piglet": "piglets/pig-moth/help.go:4", "evidence": "TestHelp"}),
            ]) + "\n",
        )
        write_file(
            os.path.join(inv, "STATUS.jsonl"),
            "\n".join([
                json.dumps({"id": "root:ui:status-bar", "status": "ported", "piglet": "piglets/pig-moth/ui.go:9", "evidence": "cap/startup.txt:1"}),
                json.dumps({"id": "root:ux:help", "status": "partial", "piglet": "piglets/pig-moth/help.go:4", "evidence": "TestHelp", "note": "not registered"}),
            ]) + "\n",
        )
        write_file(
            os.path.join(inv, "COVERED.tsv"),
            "src/plugins\tplugins\nsrc/legacy\tdeferred:out of scope\n",
        )

        # Unassigned frontier (src/dialogs) causes exit 1 by default
        res = run_cmd([sys.executable, FRONTIER, "--validate", "--json", inv])
        self.assertEqual(res.returncode, 1, res.stderr)
        data = json.loads(res.stdout)
        self.assertEqual(data["errors"], {})
        summary = data["inventories"][0]
        self.assertEqual(summary["total"], 3)
        self.assertEqual(summary["status"], {"ported": 1, "partial": 2})
        self.assertEqual(summary["area"], {"ui": 1, "ux": 1, "backend": 1})
        self.assertEqual(len(summary["unassigned"]), 1)
        self.assertEqual(len(summary["in_flight"]), 1)
        self.assertEqual(len(summary["deferred"]), 1)

        # With --allow-frontier, valid inventory exits 0
        res_ok = run_cmd([sys.executable, FRONTIER, "--validate", "--allow-frontier", inv])
        self.assertEqual(res_ok.returncode, 0, res_ok.stderr)

    def test_validation_rejects_bad_rows(self):
        inv = os.path.join(self.tmp, "bad-inv")
        bad_rows = [
            # unknown status
            {"id": "a:ui:one", "area": "ui", "kind": "w", "title": "t", "upstream": "src/a.ts:1", "status": "invented", "piglet": None, "differs": "", "observe": "x"},
            # missing upstream
            {"id": "a:ui:two", "area": "ui", "kind": "w", "title": "t", "upstream": "", "status": "missing", "piglet": None, "differs": "", "observe": "x"},
            # duplicate id
            {"id": "a:ui:one", "area": "ui", "kind": "w", "title": "t", "upstream": "src/b.ts:2", "status": "missing", "piglet": None, "differs": "", "observe": "x"},
            # absolute local path in upstream & piglet
            {"id": "a:ui:three", "area": "ui", "kind": "w", "title": "t", "upstream": "/Users/alice/src/c.ts:3", "status": "ported", "piglet": "/tmp/foo.go:1", "differs": "", "observe": "x"},
        ]
        write_file(
            os.path.join(inv, "node.jsonl"),
            "\n".join(json.dumps(r) for r in bad_rows) + "\n",
        )
        res = run_cmd([sys.executable, FRONTIER, "--validate", "--allow-frontier", inv])
        self.assertEqual(res.returncode, 1)
        self.assertIn("unknown status", res.stderr)
        self.assertIn("missing or empty 'upstream'", res.stderr)
        self.assertIn("duplicate id 'a:ui:one'", res.stderr)
        self.assertIn("absolute local path", res.stderr)


class ParitySpecTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="hp-parity-")

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_valid_spec_validate_only(self):
        spec_path = os.path.join(self.tmp, "spec.json")
        write_file(
            spec_path,
            json.dumps({
                "cols": 120,
                "rows": 40,
                "ready": "moth>",
                "apps": {"upstream": {"cmd": ["moth"], "home": "isolated"}},
                "scenarios": {"startup": [], "help": [["type", "/help", 0.5], ["keys", ["Enter"], 0.5]]},
            }),
        )
        res = run_cmd([sys.executable, PARITY, "--validate-only", spec_path])
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("valid spec", res.stdout)

    def test_invalid_spec_rejected(self):
        spec_path = os.path.join(self.tmp, "bad.json")
        write_file(
            spec_path,
            json.dumps({
                "apps": {"upstream": {"cmd": ["moth"], "home": "bogus"}},
                "scenarios": {"startup": [["unknown_step", "x", 1]]},
            }),
        )
        res = run_cmd([sys.executable, PARITY, "--validate-only", spec_path])
        self.assertEqual(res.returncode, 2)
        self.assertIn("error:", res.stderr)


class RealHomeSafetyTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="hp-realhome-")

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_verify_only_copies_and_verifies_originals_unchanged(self):
        pig_agent = os.path.join(self.tmp, "real-pig-agent")
        up_state = os.path.join(self.tmp, "real-up-state")
        out_dir = os.path.join(self.tmp, "out")
        write_file(os.path.join(pig_agent, "settings.json"), '{"theme":"dark"}\n')
        write_file(os.path.join(up_state, "config.yaml"), "profile: default\n")

        res = run_cmd([
            "sh", REAL_HOME,
            "--verify-only",
            "--out", out_dir,
            "--upstream", "moth",
            "--piglet", "pig-moth",
            "--pig-agent-dir", pig_agent,
            "--upstream-state", up_state,
        ])
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("pig_agent_sha256=", res.stdout)

    def test_refuses_piglet_running_against_real_agent_dir(self):
        pig_agent = os.path.join(self.tmp, "real-pig-agent")
        out_dir = os.path.join(self.tmp, "out")
        write_file(os.path.join(pig_agent, "settings.json"), '{"theme":"dark"}\n')

        res = run_cmd([
            "sh", REAL_HOME,
            "--verify-only",
            "--out", out_dir,
            "--upstream", "moth",
            "--piglet", f"PIG_CODING_AGENT_DIR={pig_agent} pig-moth",
            "--pig-agent-dir", pig_agent,
        ])
        self.assertEqual(res.returncode, 2)
        self.assertIn("refusing to run piglet against real agent directory", res.stderr)


class VerifyTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="hp-verify-")

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_assertions_pass_and_fail(self):
        up = os.path.join(self.tmp, "cap", "upstream")
        pg = os.path.join(self.tmp, "cap", "piglet")
        write_file(os.path.join(up, "startup.txt"), "moth> ready 12%\n")
        write_file(os.path.join(up, "startup.ansi"), "\x1b[38;2;0;180;255m>\x1b[0m\n")
        write_file(os.path.join(up, "startup.cursor"), "6,1\n")
        write_file(os.path.join(up, "startup.meta"), "title=moth - repo cursor=6,1\n")

        write_file(os.path.join(pg, "startup.txt"), "pig-moth> ready 12%\n")
        write_file(os.path.join(pg, "startup.ansi"), "\x1b[38;2;0;180;255m>\x1b[0m\n")
        write_file(os.path.join(pg, "startup.cursor"), "6,1\n")
        write_file(os.path.join(pg, "startup.meta"), "title=pig-moth - repo cursor=6,1\n")

        checks_ok = os.path.join(self.tmp, "checks-ok.json")
        write_file(checks_ok, json.dumps({
            "checks": [
                {"label": "percent", "type": "regex", "scenario": "startup", "pattern": r"\d+%"},
                {"label": "accent", "type": "ansi_contains", "scenario": "startup", "needle": "\x1b[38;2;0;180;255m>"},
                {"label": "cursor col", "type": "cursor_col_eq", "scenario": "startup"},
                {"label": "hw cursor", "type": "no_fake_cursor", "scenario": "startup"},
                {"label": "title", "type": "title_eq", "scenario": "startup", "normalize": [["pig-moth", "moth"]]},
            ]
        }))
        res = run_cmd([sys.executable, VERIFY, "--upstream", up, "--piglet", pg, "--checks", checks_ok])
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertIn("5 checks passed, 0 failed", res.stdout)

        checks_fail = os.path.join(self.tmp, "checks-fail.json")
        write_file(checks_fail, json.dumps([
            {"label": "missing text", "type": "contains", "scenario": "startup", "needle": "NOT_THERE"},
        ]))
        res_fail = run_cmd([sys.executable, VERIFY, "--upstream", up, "--piglet", pg, "--checks", checks_fail])
        self.assertEqual(res_fail.returncode, 1)
        self.assertIn("FAIL missing text", res_fail.stdout)


class ScrubTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="hp-scrub-")

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_scrub_and_check_with_invented_values(self):
        fake_home = "/opt/demo-homes/jdoe"
        fake_host = "workstation-99.lan"
        fake_user = "jdoe"
        priv_file = os.path.join(self.tmp, "private-names.txt")
        write_file(priv_file, "# invented private providers\nacme-internal-llm=PROVIDER_A\nsecret-plugin-x\n")

        cap_dir = os.path.join(self.tmp, "captures")
        rec = os.path.join(cap_dir, "startup.txt")
        write_file(
            rec,
            f"home={fake_home}/work/proj\n"
            f"alt=/var/cache/{fake_user}/buf\n"
            f"host=workstation-99 and {fake_host}\n"
            f"provider=acme-internal-llm plugin=secret-plugin-x\n",
        )

        # Check must fail before scrubbing and name file:line
        res_before = run_cmd([
            sys.executable, SCRUB, "check",
            "--home", fake_home,
            "--hostname", fake_host,
            "--user", fake_user,
            "--private-names", priv_file,
            cap_dir,
        ])
        self.assertEqual(res_before.returncode, 1)
        self.assertIn("startup.txt:1:", res_before.stderr)
        self.assertIn("startup.txt:3:", res_before.stderr)
        self.assertIn("startup.txt:4:", res_before.stderr)

        # Scrub in place
        res_scrub = run_cmd([
            sys.executable, SCRUB, "scrub",
            "--home", fake_home,
            "--hostname", fake_host,
            "--user", fake_user,
            "--private-names", priv_file,
            cap_dir,
        ])
        self.assertEqual(res_scrub.returncode, 0, res_scrub.stderr)

        with open(rec, encoding="utf-8") as f:
            scrubbed = f.read()
        self.assertIn("home=~/work/proj", scrubbed)
        self.assertIn("alt=/var/cache/USER/buf", scrubbed)
        self.assertIn("host=HOSTNAME and HOSTNAME", scrubbed)
        self.assertIn("provider=PROVIDER_A plugin=REDACTED", scrubbed)

        # Check must now pass
        res_after = run_cmd([
            sys.executable, SCRUB, "check",
            "--home", fake_home,
            "--hostname", fake_host,
            "--user", fake_user,
            "--private-names", priv_file,
            cap_dir,
        ])
        self.assertEqual(res_after.returncode, 0, res_after.stderr)

    def test_check_staged_in_git_repo(self):
        repo = os.path.join(self.tmp, "repo")
        os.makedirs(repo)
        self.assertEqual(run_cmd(["git", "init", "-q"], cwd=repo).returncode, 0)
        write_file(os.path.join(repo, "code_test.go"), 'package x\n// host: nebula-box-77\n')
        self.assertEqual(run_cmd(["git", "add", "code_test.go"], cwd=repo).returncode, 0)

        res_fail = run_cmd([
            sys.executable, SCRUB, "check",
            "--staged",
            "--repo", repo,
            "--home", "/opt/demo-homes/zoe",
            "--hostname", "nebula-box-77.local",
            "--user", "zoe",
        ])
        self.assertEqual(res_fail.returncode, 1)
        self.assertIn("code_test.go:2:", res_fail.stderr)

        write_file(os.path.join(repo, "code_test.go"), 'package x\n// host: HOSTNAME\n')
        self.assertEqual(run_cmd(["git", "add", "code_test.go"], cwd=repo).returncode, 0)
        res_ok = run_cmd([
            sys.executable, SCRUB, "check",
            "--staged",
            "--repo", repo,
            "--home", "/opt/demo-homes/zoe",
            "--hostname", "nebula-box-77.local",
            "--user", "zoe",
        ])
        self.assertEqual(res_ok.returncode, 0, res_ok.stderr)


if __name__ == "__main__":
    unittest.main()
