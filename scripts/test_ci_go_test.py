"""Regression cases for the Go log seen in the terminal and GitHub Actions,
plus isolated per-package empty-DB execution, OID/ownership verification,
URL/KV DSN hardening, and signal/timeout cleanup guards.
"""
import contextlib
import io
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_go_test
import ci_shard  # noqa: E402
import ci_pg_isolation  # noqa: E402


class SummaryTest(unittest.TestCase):
    def run_case(self, log, status, actions=True):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            fake = root / "go"
            fake.write_text('#!/bin/sh\n[ "$*" = "test -p 1 -count=1 ./..." ] || exit 96\n'
                            'printf "%s" "$LOG"\nexit "$CODE"\n', encoding="utf-8")
            fake.chmod(0o700)
            summary = root / "summary"
            summary.write_text("existing\n", encoding="utf-8")
            env = dict(os.environ, PATH=tmp + os.pathsep + os.environ["PATH"], LOG=log,
                       CODE=str(status), GITHUB_ACTIONS="true" if actions else "false",
                       GITHUB_STEP_SUMMARY=str(summary))
            cmd = [sys.executable, "-B", str(Path(__file__).with_name("ci_go_test.py")),
                   "-p", "1", "-count=1", "./..."]
            result = subprocess.run(cmd, env=env, capture_output=True, text=True, check=False)
            self.assertEqual(result.returncode, status)
            self.assertEqual(result.stdout, log)
            return result.stderr, summary.read_text(encoding="utf-8")

    def test_empty_packages_are_not_failures(self):
        msg, summary = self.run_case("ok\thiops/tools/layoutcheck/layout/test\t0.009s\n"
                                     "?   \thiops/web/node_modules/flatted/golang/pkg/flatted\t[no test files]\n", 0)
        self.assertEqual(msg, "")
        self.assertEqual(summary, "existing\n")

    def test_failures_before_tail_are_visible_without_values(self):
        log = ("--- FAIL: TestOne (0.02s)\n    example.go:6: private-fixture\n"
               "    --- FAIL: TestOne/private-fixture (0.02s)\n"
               "--- FAIL: TestTwo (0.00s)\nFAIL\nFAIL\thiops/internal/deploy/api/test\t2.8s\n"
               "FAIL\thiops/internal/app [build failed]\n"
               "?   \thiops/tools/layoutcheck\t[no test files]\nFAIL\n")
        msg, summary = self.run_case(log, 1)
        self.assertIn("::error", msg)
        self.assertTrue(summary.startswith("existing\n"))
        for text in (msg, summary):
            self.assertIn("hiops/internal/deploy/api/test", text)
            self.assertIn("TestOne, TestTwo", text)
            self.assertIn("hiops/internal/app", text)
            self.assertNotIn("private-fixture", text)
            self.assertNotIn("layoutcheck", text)

    def test_local_fallback_preserves_status(self):
        msg, summary = self.run_case("FAIL\n", 2, False)
        self.assertIn("退出码 2", msg)
        self.assertNotIn("::error", msg)
        self.assertEqual(summary, "existing\n")


class IsolationGuardTest(unittest.TestCase):
    CID = "a" * 64
    RUN_ID = "0123456789abcdef"

    def test_validate_run_config_enforces_worker_cap_and_forbids_template(self):
        self.assertEqual(
            ci_pg_isolation.validate_run_config(1, self.CID, self.RUN_ID, "hiops_ci", "127.0.0.1:54321", {}),
            ("127.0.0.1", 54321),
        )
        self.assertEqual(
            ci_pg_isolation.validate_run_config(2, self.CID, self.RUN_ID, "hiops_ci", "127.0.0.1:54321", {}),
            ("127.0.0.1", 54321),
        )
        for bad_workers in (0, 3, 4, -1):
            with self.assertRaises(ci_pg_isolation.IsolationError):
                ci_pg_isolation.validate_run_config(bad_workers, self.CID, self.RUN_ID, "hiops_ci", "127.0.0.1:54321", {})
        with self.assertRaises(ci_pg_isolation.IsolationError):
            ci_pg_isolation.validate_run_config(1, self.CID, self.RUN_ID, "hiops_ci", "10.0.0.5:5432", {})
        with self.assertRaises(ci_pg_isolation.IsolationError):
            ci_pg_isolation.validate_run_config(
                1, self.CID, self.RUN_ID, "hiops_ci", "127.0.0.1:54321",
                {"HIOPS_TEST_TEMPLATE_DB": "some_tpl"},
            )

    def test_rewrite_dsn_supports_url_and_kv_and_rejects_external_or_query_overrides(self):
        target = f"hiops_ci_{self.RUN_ID}_p0001"
        url_out = ci_pg_isolation.rewrite_dsn_database(
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&search_path=old",
            "127.0.0.1", 54321, "hiops_ci", target,
        )
        self.assertEqual(url_out, f"postgres://hiops_ci:secret99@127.0.0.1:54321/{target}?sslmode=disable")

        kv_out = ci_pg_isolation.rewrite_dsn_database(
            "host=127.0.0.1 port=54321 user=hiops_ci password='s e\\'c' dbname=hiops_ci sslmode=disable",
            "127.0.0.1", 54321, "hiops_ci", target,
        )
        self.assertIn(f"dbname={target}", kv_out)
        self.assertIn("host=127.0.0.1", kv_out)
        self.assertIn("port=54321", kv_out)

        # Reject external targets, URL query location/identity overrides, duplicate keys, multi-host, fragments
        for bad in (
            "postgres://hiops_ci:secret99@127.0.0.1:15452/hiops_ci?sslmode=disable",
            "postgres://hiops_ci:secret99@192.0.2.10:54321/hiops_ci?sslmode=disable",
            "postgres://other:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&dbname=other_db",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&DBNAME=other_db",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&%64bname=other_db",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&database=other_db",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&host=127.0.0.1",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&hostaddr=127.0.0.1",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&port=54321",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&user=hiops_ci",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&service=prod",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&options=-c%20role=other",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci?sslmode=disable&sslmode=require",
            "postgres://hiops_ci:secret99@127.0.0.1:54321,127.0.0.1:54321/hiops_ci?sslmode=disable",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/hiops_ci#frag",
            "postgres://hiops_ci:secret99@127.0.0.1:54321/a/b?sslmode=disable",
            "host=127.0.0.1 port=15452 user=hiops_ci dbname=hiops_ci",
            "host=127.0.0.1 hostaddr=192.0.2.10 port=54321 user=hiops_ci dbname=hiops_ci",
            "host=127.0.0.1 port=54321 user=hiops_ci dbname=hiops_ci DBNAME=other",
            "host=127.0.0.1 port=54321 user=hiops_ci dbname=hiops_ci service=prod",
            "host=127.0.0.1 port=54321 user=hiops_ci dbname=hiops_ci options='-c search_path=public'",
            "host=127.0.0.1,127.0.0.1 port=54321 user=hiops_ci dbname=hiops_ci",
        ):
            with self.assertRaises(ci_pg_isolation.IsolationError, msg=f"should reject: {bad}"):
                ci_pg_isolation.rewrite_dsn_database(bad, "127.0.0.1", 54321, "hiops_ci", target)

        redacted = ci_pg_isolation.redact_secrets("err postgres://hiops_ci:topsecret@127.0.0.1:54321/db password=xyz")
        self.assertNotIn("topsecret", redacted)
        self.assertNotIn("xyz", redacted)


class IsolatedRunnerTest(unittest.TestCase):
    CID = "b" * 64
    RUN_ID = "fedcba9876543210"
    OWNER = "hiops_ci"
    ADDR = "127.0.0.1:54399"
    SECRET = "ephemeral-secret-token-xyz"

    def _write_fake_docker(
        self,
        root,
        state_dir,
        *,
        label_run=None,
        port=None,
        preseeded_dbs=None,
        fail_drop=False,
        keep_created_on_drop=False,
    ):
        """Stateful OID-aware fake docker+psql shim.

        dbs.json stores {"next_oid": int, "dbs": {name: {"oid": int, "owner": str, "is_template": bool}}}.
        """
        label_run = label_run or self.RUN_ID
        port = port or self.ADDR
        dbs_file = state_dir / "dbs.json"
        if not dbs_file.exists():
            init_data = {"next_oid": 20001, "dbs": dict(preseeded_dbs or {})}
            dbs_file.write_text(json.dumps(init_data), encoding="utf-8")
        script = root / "docker"
        script.write_text(
            f'''#!{sys.executable}
import fcntl, json, re, sys
from pathlib import Path

state = Path({str(state_dir)!r})
dbs_file = state / "dbs.json"
lock_file = state / "dbs.lock"
events_file = state / "events.log"
fail_drop = {fail_drop!r}
keep_created_on_drop = {keep_created_on_drop!r}

def load_state():
    return json.loads(dbs_file.read_text(encoding="utf-8"))

def save_state(d):
    dbs_file.write_text(json.dumps(d), encoding="utf-8")

def log_event(msg):
    with open(events_file, "a", encoding="utf-8") as f:
        f.write(msg + "\\n")

args = sys.argv[1:]
if args[0] == "inspect":
    print("{self.CID}|true|true|{label_run}|pg")
    sys.exit(0)
if args[0] == "port":
    print("{port}")
    sys.exit(0)
if args[0] == "exec":
    sqls = []
    i = 0
    while i < len(args):
        if args[i] == "-c" and i + 1 < len(args):
            sqls.append(args[i + 1])
            i += 2
        elif args[i] == "-Atqc" and i + 1 < len(args):
            sqls.append(args[i + 1])
            i += 2
        else:
            i += 1
    with open(lock_file, "a+", encoding="utf-8") as lf:
        fcntl.flock(lf.fileno(), fcntl.LOCK_EX)
        st = load_state()
        dbs = st["dbs"]
        for sql in sqls:
            log_event("SQL:" + sql)
            if re.search(r"\\bTEMPLATE\\b", sql, re.I):
                print("FORBIDDEN TEMPLATE CLAUSE", file=sys.stderr)
                sys.exit(99)
            m_create = re.match(r'^CREATE DATABASE "([^"]+)" OWNER "([^"]+)";$', sql)
            if m_create:
                name, owner = m_create.group(1), m_create.group(2)
                if name in dbs:
                    print(f'ERROR:  database "{{name}}" already exists', file=sys.stderr)
                    sys.exit(1)
                oid = st["next_oid"]
                st["next_oid"] += 1
                dbs[name] = {{"oid": oid, "owner": owner, "is_template": False}}
                save_state(st)
                continue
            m_oid = re.match(r"^SELECT oid FROM pg_database WHERE datname = '([^']+)' AND NOT datistemplate AND pg_catalog\\.pg_get_userbyid\\(datdba\\) = '([^']+)';$", sql)
            if m_oid:
                name, owner = m_oid.group(1), m_oid.group(2)
                rec = dbs.get(name)
                if rec and rec["owner"] == owner and not rec.get("is_template", False):
                    print(rec["oid"])
                continue
            m_inspect = re.match(r"^SELECT datname \\|\\| '\\|' \\|\\| oid::text \\|\\| '\\|' \\|\\| pg_catalog\\.pg_get_userbyid\\(datdba\\) \\|\\| '\\|' \\|\\| datistemplate::text FROM pg_database WHERE datname = '([^']+)' OR oid = (\\d+) ORDER BY oid;$", sql)
            if m_inspect:
                name, target_oid = m_inspect.group(1), int(m_inspect.group(2))
                matched = []
                for k, v in dbs.items():
                    if k == name or v["oid"] == target_oid:
                        matched.append((v["oid"], k, v["owner"], "true" if v.get("is_template") else "false"))
                for oid, k, owner, tmpl in sorted(matched):
                    print(f"{{k}}|{{oid}}|{{owner}}|{{tmpl}}")
                continue
            m_drop = re.match(r'^DROP DATABASE IF EXISTS "([^"]+)" WITH \\(FORCE\\);$', sql)
            if m_drop:
                if fail_drop:
                    print("simulated drop failure", file=sys.stderr)
                    sys.exit(1)
                if not keep_created_on_drop:
                    dbs.pop(m_drop.group(1), None)
                    save_state(st)
                continue
            if sql.startswith("SELECT count(*) FROM pg_catalog.pg_stat_activity "):
                print(0)
                continue
            m_verify = re.match(r"^SELECT datname \\|\\| '\\|' \\|\\| oid::text \\|\\| '\\|' \\|\\| pg_catalog\\.pg_get_userbyid\\(datdba\\) \\|\\| '\\|' \\|\\| datistemplate::text FROM pg_database WHERE starts_with\\(datname, '([^']+)'\\)(?: OR oid IN \\(([0-9, ]+)\\))? ORDER BY datname, oid;$", sql)
            if m_verify:
                prefix = m_verify.group(1)
                oid_set = set(int(x.strip()) for x in m_verify.group(2).split(",")) if m_verify.group(2) else set()
                matched = []
                for k, v in dbs.items():
                    if k.startswith(prefix) or v["oid"] in oid_set:
                        matched.append((k, v["oid"], v["owner"], "true" if v.get("is_template") else "false"))
                for k, oid, owner, tmpl in sorted(matched):
                    print(f"{{k}}|{{oid}}|{{owner}}|{{tmpl}}")
                continue
            print("unexpected sql: " + sql, file=sys.stderr)
            sys.exit(98)
    sys.exit(0)
sys.exit(97)
''',
            encoding="utf-8",
        )
        script.chmod(0o700)
        return script

    def _base_env(self, root, extra=None):
        dsn = f"postgres://{self.OWNER}:{self.SECRET}@{self.ADDR}/hiops_ci?sslmode=disable"
        env = dict(
            os.environ,
            PATH=str(root) + os.pathsep + os.environ["PATH"],
            HIOPS_TEST_DATABASE_URL=dsn,
            HIOPS_TEST_CATALOG_DSN=dsn,
            HIOPS_TEST_RELEASE_DSN=dsn,
            GITHUB_ACTIONS="true",
        )
        env.pop("HIOPS_TEST_TEMPLATE_DB", None)
        env.pop("CI_TEST_TEMPLATE_DB", None)
        if extra:
            env.update(extra)
        return env

    def _base_cmd(self, workers, audit_path=None, go_args=None, extra_wrapper_args=None):
        cmd = [
            sys.executable,
            "-B",
            str(Path(__file__).with_name("ci_go_test.py")),
            "--isolated-pg-workers", str(workers),
            "--pg-container-id", self.CID,
            "--pg-run-id", self.RUN_ID,
            "--pg-owner", self.OWNER,
            "--pg-addr", self.ADDR,
        ]
        if audit_path:
            cmd.extend(["--audit-json", str(audit_path)])
        if extra_wrapper_args:
            cmd.extend(extra_wrapper_args)
        cmd.append("--")
        cmd.extend(go_args or ["-p", "1", "-count=1", "-timeout=20m", "./..."])
        return cmd

    def test_workers_1_and_2_parity_heavy_order_three_dsns_and_zero_residual(self):
        pkgs = [
            "hiops/internal/alpha/test",
            "hiops/internal/tools/empty",
            "hiops/internal/app/test",
            "hiops/internal/cmdb/catalog/test",
        ]
        audits = {}
        for workers in (1, 2):
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                state = root / "state"
                state.mkdir()
                self._write_fake_docker(root, state)
                go_bin = root / "go"
                go_bin.write_text(
                    f'''#!{sys.executable}
import json, os, sys, time
from pathlib import Path
from urllib.parse import urlsplit

state = Path({str(state)!r})
args = sys.argv[1:]
if args[0] == "list":
    for p in {pkgs!r}:
        print(p)
    sys.exit(0)
if args[0] == "test":
    pkg = args[-1]
    assert "-p" in args and args[args.index("-p") + 1] == "1", args
    assert "-count=1" in args, args
    assert "-timeout=20m" in args, args
    dsns = [os.environ["HIOPS_TEST_DATABASE_URL"], os.environ["HIOPS_TEST_CATALOG_DSN"], os.environ["HIOPS_TEST_RELEASE_DSN"]]
    assert len(set(dsns)) == 1, dsns
    db_name = urlsplit(dsns[0]).path.lstrip("/")
    rec = state / "seen.jsonl"
    with open(rec, "a", encoding="utf-8") as f:
        f.write(json.dumps({{"pkg": pkg, "db": db_name}}) + "\\n")
    time.sleep(0.04)
    if pkg.endswith("/empty"):
        print(f"?   \\t{{pkg}}\\t[no test files]")
    else:
        print("=== RUN   TestOk")
        print("--- PASS: TestOk (0.01s)")
        print(f"ok  \\t{{pkg}}\\t0.020s")
    sys.exit(0)
sys.exit(90)
''',
                    encoding="utf-8",
                )
                go_bin.chmod(0o700)
                audit_path = root / "audit.json"
                res = subprocess.run(
                    self._base_cmd(workers, audit_path=audit_path, go_args=["-p", "1", "-count=1", "-timeout=20m", "-v", "./..."]),
                    env=self._base_env(root),
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(res.returncode, 0, res.stderr)
                audit = json.loads(audit_path.read_text(encoding="utf-8"))
                audits[workers] = audit
                self.assertEqual(audit["ordered_packages"][:2], ["hiops/internal/app/test", "hiops/internal/cmdb/catalog/test"])
                self.assertEqual(set(audit["enumerated_packages"]), set(pkgs))
                self.assertEqual(set(audit["completed_packages"]), set(pkgs))
                self.assertEqual(audit["missing_packages"], [])
                self.assertEqual(audit["cleanup"]["residual_dbs"], [])
                self.assertEqual(audit["cleanup"]["cleanup_errors"], [])
                self.assertEqual(len(audit["cleanup"]["created_dbs"]), len(pkgs))
                self.assertEqual(len(audit["cleanup"]["created_db_oids"]), len(pkgs))
                seen_rows = [json.loads(line) for line in (state / "seen.jsonl").read_text().splitlines()]
                self.assertEqual(len({r["db"] for r in seen_rows}), len(pkgs))
                events = (state / "events.log").read_text()
                self.assertNotRegex(events, r"(?i)\bTEMPLATE\b")

        self.assertEqual(audits[1]["totals"], audits[2]["totals"])
        self.assertEqual(audits[1]["totals"]["top_pass"], 3)
        self.assertEqual(audits[1]["totals"]["top_skip"], 0)
        self.assertEqual(audits[1]["totals"]["subtest_skip"], 0)

    def _write_split_fake_go(self, root, state, pkgs, test_dir):
        go_bin = root / "go"
        go_bin.write_text(
            f'''#!{sys.executable}
import json, os, sys
from pathlib import Path
from urllib.parse import urlsplit

state = Path({str(state)!r})
args = sys.argv[1:]
if args[0] == "list":
    if "-f" in args:
        for pkg in args[args.index("--") + 1:]:
            print(pkg + "\\t" + {str(test_dir)!r} + "\\tdemo_test.go\\tdemo_x_test.go")
    else:
        for p in {pkgs!r}:
            print(p)
    sys.exit(0)
if args[0] == "test":
    db = urlsplit(os.environ["HIOPS_TEST_DATABASE_URL"]).path.lstrip("/")
    with open(state / "seen.jsonl", "a", encoding="utf-8") as f:
        f.write(json.dumps({{"args": args, "db": db}}) + "\\n")
    print("--- PASS: TestOk (0.01s)")
    print("ok  \\t" + args[-1] + "\\t0.020s")
    sys.exit(0)
sys.exit(90)
''',
            encoding="utf-8",
        )
        go_bin.chmod(0o700)

    def test_split_package_parts_run_with_own_db_and_disjoint_filters(self):
        app, alpha = "hiops/internal/app/test", "hiops/internal/alpha/test"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            test_dir = root / "src"
            test_dir.mkdir()
            (test_dir / "demo_test.go").write_text(
                "package demo\nfunc TestMain(m *testing.M) {}\nfunc TestA(t *testing.T) {}\nfunc TestB(t *testing.T) {}\n",
                encoding="utf-8")
            (test_dir / "demo_x_test.go").write_text("package demo_test\nfunc TestC(t *testing.T) {}\n", encoding="utf-8")
            self._write_fake_docker(root, state)
            self._write_split_fake_go(root, state, [app, alpha], test_dir)
            audit_path = root / "audit.json"
            res = subprocess.run(
                self._base_cmd(2, audit_path=audit_path,
                               go_args=["-p", "1", "-count=1", "-timeout=20m", app + "@2/2", alpha, app + "@1/2"]),
                env=self._base_env(root), capture_output=True, text=True, check=False,
            )
            self.assertEqual(res.returncode, 0, res.stderr)
            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertEqual(audit["enumerated_packages"], [app + "@2/2", app + "@1/2", alpha])
            self.assertEqual(set(audit["completed_packages"]), set(audit["enumerated_packages"]))
            self.assertEqual(audit["missing_packages"], [])
            self.assertEqual(audit["cleanup"]["residual_dbs"], [])
            rows = [json.loads(line) for line in (state / "seen.jsonl").read_text().splitlines()]
            self.assertEqual(len({r["db"] for r in rows}), 3)
            by_filter = {}
            for r in rows:
                args = r["args"]
                self.assertEqual(args[-1], app if "-run" in args or "-skip" in args else alpha)
                for flag in ("-run", "-skip"):
                    if flag in args:
                        by_filter[flag] = args[args.index(flag) + 1]
            groups = ci_shard.partition(["TestA", "TestB", "TestC"], 2)
            self.assertEqual(by_filter["-run"], "^(?:" + "|".join(groups[0]) + ")$")
            self.assertEqual(by_filter["-skip"], "^(?:" + "|".join(groups[0]) + ")$")

    def test_split_package_rejects_mixed_or_filtered_runs(self):
        app = "hiops/internal/app/test"
        cases = [
            [app, app + "@1/2"],
            [app + "@1/2", app + "@1/3"],
            ["-run", "TestA", app + "@1/2"],
            [app + "@3/2"],
        ]
        for patterns in cases:
            with self.subTest(patterns=patterns), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                state = root / "state"
                state.mkdir()
                self._write_fake_docker(root, state)
                self._write_split_fake_go(root, state, [app], root)
                res = subprocess.run(
                    self._base_cmd(1, go_args=["-p", "1", "-count=1", *patterns]),
                    env=self._base_env(root), capture_output=True, text=True, check=False,
                )
                self.assertEqual(res.returncode, 2, res.stderr)
                self.assertFalse((state / "seen.jsonl").exists())

    def test_preexisting_same_name_db_is_preserved_on_create_collision(self):
        target = f"hiops_ci_{self.RUN_ID}_p0001"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(
                root,
                state,
                preseeded_dbs={target: {"oid": 16385, "owner": self.OWNER, "is_template": False}},
            )
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import sys
if sys.argv[1] == "list":
    print("hiops/tools/layoutcheck")
    sys.exit(0)
sys.exit(99)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            audit_path = root / "audit.json"
            res = subprocess.run(
                self._base_cmd(1, audit_path=audit_path),
                env=self._base_env(root),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 1)
            self.assertIn("already exists", res.stderr)
            dbs = json.loads((state / "dbs.json").read_text())["dbs"]
            self.assertIn(target, dbs)
            self.assertEqual(dbs[target]["oid"], 16385)
            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertEqual(audit["cleanup"]["attempted_dbs"], [target])
            self.assertEqual(audit["cleanup"]["created_dbs"], [])
            self.assertEqual(audit["cleanup"]["residual_dbs"], [])
            self.assertEqual(audit["cleanup"]["unregistered_prefix_dbs"], [f"{target}:16385:{self.OWNER}"])

    def test_unregistered_sibling_prefix_db_preserved_and_not_counted_as_residual(self):
        sibling = f"hiops_ci_{self.RUN_ID}_p9999"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(
                root,
                state,
                preseeded_dbs={sibling: {"oid": 16385, "owner": self.OWNER, "is_template": False}},
            )
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import sys
if sys.argv[1] == "list":
    print("hiops/tools/layoutcheck")
    sys.exit(0)
print("?   \\thiops/tools/layoutcheck\\t[no test files]")
sys.exit(0)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            audit_path = root / "audit.json"
            res = subprocess.run(
                self._base_cmd(1, audit_path=audit_path),
                env=self._base_env(root),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 0, res.stderr)
            dbs = json.loads((state / "dbs.json").read_text())["dbs"]
            self.assertEqual(list(dbs.keys()), [sibling])
            self.assertEqual(dbs[sibling]["oid"], 16385)
            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertEqual(audit["cleanup"]["created_dbs"], [f"hiops_ci_{self.RUN_ID}_p0001"])
            self.assertEqual(audit["cleanup"]["residual_dbs"], [])
            self.assertEqual(audit["cleanup"]["cleanup_errors"], [])
            self.assertEqual(audit["cleanup"]["unregistered_prefix_dbs"], [f"{sibling}:16385:{self.OWNER}"])

    def test_same_name_replaced_oid_is_preserved_and_fails_run(self):
        target = f"hiops_ci_{self.RUN_ID}_p0001"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import json, sys
from pathlib import Path
state = Path({str(state)!r})
if sys.argv[1] == "list":
    print("hiops/internal/replace_test")
    sys.exit(0)
st = json.loads((state / "dbs.json").read_text())
st["dbs"][{target!r}] = {{"oid": 29999, "owner": {self.OWNER!r}, "is_template": False}}
(state / "dbs.json").write_text(json.dumps(st))
print("ok\\thiops/internal/replace_test\\t0.001s")
sys.exit(0)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            audit_path = root / "audit.json"
            res = subprocess.run(
                self._base_cmd(1, audit_path=audit_path),
                env=self._base_env(root),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 1)
            self.assertIn("已被同名异 OID=29999", res.stderr)
            dbs = json.loads((state / "dbs.json").read_text())["dbs"]
            self.assertEqual(dbs[target]["oid"], 29999)
            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertTrue(any("29999" in e for e in audit["cleanup"]["cleanup_errors"]))

    def test_owner_changed_on_created_oid_is_preserved_and_fails_run(self):
        target = f"hiops_ci_{self.RUN_ID}_p0001"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import json, sys
from pathlib import Path
state = Path({str(state)!r})
if sys.argv[1] == "list":
    print("hiops/internal/owner_drift")
    sys.exit(0)
st = json.loads((state / "dbs.json").read_text())
st["dbs"][{target!r}]["owner"] = "other_owner"
(state / "dbs.json").write_text(json.dumps(st))
print("ok\\thiops/internal/owner_drift\\t0.001s")
sys.exit(0)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            audit_path = root / "audit.json"
            res = subprocess.run(
                self._base_cmd(1, audit_path=audit_path),
                env=self._base_env(root),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 1)
            self.assertIn("归属异常", res.stderr)
            dbs = json.loads((state / "dbs.json").read_text())["dbs"]
            self.assertIn(target, dbs)
            self.assertEqual(dbs[target]["owner"], "other_owner")
            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertEqual(audit["cleanup"]["residual_dbs"], [target])
            self.assertTrue(any("归属异常" in e for e in audit["cleanup"]["cleanup_errors"]))

    def test_parallel_failures_build_error_subtest_skip_and_redaction(self):
        pkgs = ["hiops/internal/pkg_a", "hiops/internal/pkg_b", "hiops/internal/pkg_empty"]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import sys
args = sys.argv[1:]
if args[0] == "list":
    for p in {pkgs!r}:
        print(p)
    sys.exit(0)
if args[0] == "test":
    pkg = args[-1]
    if pkg.endswith("pkg_a"):
        print("--- FAIL: TestSecret (0.01s)")
        print("    --- FAIL: TestSecret/private-secret-arg (0.01s)")
        print("    --- SKIP: TestWithSub/sub-skipped (0.00s)")
        print("FAIL")
        print(f"FAIL\\t{{pkg}}\\t0.020s")
        sys.exit(1)
    if pkg.endswith("pkg_b"):
        print(f"FAIL\\t{{pkg}} [build failed]")
        sys.exit(2)
    print(f"?   \\t{{pkg}}\\t[no test files]")
    sys.exit(0)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            summary = root / "summary"
            summary.write_text("existing\n", encoding="utf-8")
            audit_path = root / "audit.json"
            res = subprocess.run(
                self._base_cmd(2, audit_path=audit_path),
                env=self._base_env(root, {"GITHUB_STEP_SUMMARY": str(summary)}),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(res.returncode, 0)
            sum_text = summary.read_text(encoding="utf-8")
            for text in (res.stderr, sum_text):
                self.assertIn("hiops/internal/pkg_a", text)
                self.assertIn("TestSecret", text)
                self.assertIn("hiops/internal/pkg_b", text)
                self.assertNotIn("private-secret-arg", text)
                self.assertNotIn(self.SECRET, text)
                self.assertNotIn("pkg_empty", text)
            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertEqual(audit["totals"]["subtest_skip"], 1)
            self.assertEqual(audit["cleanup"]["residual_dbs"], [])
            self.assertEqual(audit["cleanup"]["cleanup_errors"], [])

    def test_rejects_external_dsn_query_dbname_unowned_container_bad_p_and_template(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)

            # 1. External port in CATALOG DSN -> exit 2, zero SQL executed
            bad_env = self._base_env(root, {
                "HIOPS_TEST_CATALOG_DSN": f"postgres://{self.OWNER}:{self.SECRET}@127.0.0.1:15452/hiops_ci?sslmode=disable"
            })
            res = subprocess.run(self._base_cmd(2), env=bad_env, capture_output=True, text=True, check=False)
            self.assertEqual(res.returncode, 2)
            self.assertNotIn(self.SECRET, res.stderr)
            self.assertFalse((state / "events.log").exists())

            # 2. Query dbname override on EACH of the 3 DSNs -> exit 2, zero SQL executed
            for env_key in ci_pg_isolation.DSN_ENV_VARS:
                q_env = self._base_env(root, {
                    env_key: f"postgres://{self.OWNER}:{self.SECRET}@{self.ADDR}/hiops_ci?sslmode=disable&dbname=other_db"
                })
                res = subprocess.run(self._base_cmd(1), env=q_env, capture_output=True, text=True, check=False)
                self.assertEqual(res.returncode, 2, f"{env_key} query dbname must fail preflight")
                self.assertNotIn(self.SECRET, res.stderr)
                self.assertFalse((state / "events.log").exists())

            # 3. Workers > 2 rejected
            res = subprocess.run(self._base_cmd(3), env=self._base_env(root), capture_output=True, text=True, check=False)
            self.assertEqual(res.returncode, 2)

            # 4. Per-package -p 2 rejected
            res = subprocess.run(
                self._base_cmd(2, go_args=["-p", "2", "-count=1", "./..."]),
                env=self._base_env(root),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 2)

            # 5. Template env rejected
            res = subprocess.run(
                self._base_cmd(1),
                env=self._base_env(root, {"HIOPS_TEST_TEMPLATE_DB": "tpl_forbidden"}),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 2)

            # 6. Unowned container run_id rejected
            self._write_fake_docker(root, state, label_run="0000000000000000")
            res = subprocess.run(self._base_cmd(1), env=self._base_env(root), capture_output=True, text=True, check=False)
            self.assertEqual(res.returncode, 2)
            self.assertFalse((state / "events.log").exists())

    def test_residual_created_db_and_drop_failure_fail_run(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state, keep_created_on_drop=True)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import sys
if sys.argv[1] == "list":
    print("hiops/internal/okpkg")
    sys.exit(0)
print("ok\\thiops/internal/okpkg\\t0.001s")
sys.exit(0)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            res = subprocess.run(self._base_cmd(1), env=self._base_env(root), capture_output=True, text=True, check=False)
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("本次建库残留", res.stderr)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state, fail_drop=True)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import sys
if sys.argv[1] == "list":
    print("hiops/internal/okpkg")
    sys.exit(0)
print("ok\\thiops/internal/okpkg\\t0.001s")
sys.exit(0)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            res_drop = subprocess.run(self._base_cmd(1), env=self._base_env(root), capture_output=True, text=True, check=False)
            self.assertNotEqual(res_drop.returncode, 0)
            self.assertIn("清理临时库", res_drop.stderr)

    def test_pkg_hard_timeout_reaps_stuck_process_group_and_drops_db(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import os, subprocess, sys, time
from pathlib import Path
state = Path({str(state)!r})
if sys.argv[1] == "list":
    print("hiops/internal/stuck_pkg")
    sys.exit(0)
if sys.argv[1] == "test":
    grand = subprocess.Popen(["sleep", "30"])
    (state / "stuck_pids.txt").write_text(f"{{os.getpid()}} {{grand.pid}}\\n", encoding="utf-8")
    time.sleep(30)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            audit_path = root / "audit.json"
            res = subprocess.run(
                self._base_cmd(1, audit_path=audit_path, extra_wrapper_args=["--pkg-hard-timeout", "0.6"]),
                env=self._base_env(root),
                capture_output=True,
                text=True,
                check=False,
                timeout=15,
            )
            self.assertEqual(res.returncode, 124, res.stderr)
            pids = [int(x) for x in (state / "stuck_pids.txt").read_text().split()]
            for pid in pids:
                alive = True
                try:
                    os.kill(pid, 0)
                except ProcessLookupError:
                    alive = False
                self.assertFalse(alive, f"stuck pid {pid} survived hard timeout")
            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertEqual(audit["packages"][0]["status"], "timeout")
            self.assertEqual(audit["cleanup"]["residual_dbs"], [])
            self.assertEqual(audit["cleanup"]["cleanup_errors"], [])

    def test_ci_script_container_cleanup_strict_ownership_matrix(self):
        """Exercise the exact remove_owned_container & cleanup functions from scripts/ci."""
        ci_script = Path(__file__).with_name("ci")
        res = subprocess.run(["bash", "-n", str(ci_script)], capture_output=True, text=True, check=False)
        self.assertEqual(res.returncode, 0, res.stderr)
        text = ci_script.read_text(encoding="utf-8")
        self.assertIn('pg_cid="$(docker run -d --rm', text)
        self.assertIn('reg_cid="$(docker run -d --rm', text)
        self.assertIn("reap_go_test_child", text)
        self.assertIn("trap 'on_signal 15' TERM", text)
        self.assertIn("--isolated-pg-workers", text)

        # Extract exact function block from scripts/ci (reap_go_test_child .. cleanup)
        start_idx = text.index("reap_go_test_child() {")
        end_idx = text.index("on_signal() {")
        funcs_src = text[start_idx:end_idx]

        run_id = "0123456789abcdef"
        pg_cid = "1" * 64
        reg_cid = "2" * 64
        unreg_cid = "9" * 64

        def run_cleanup_case(case_pg_cid, case_reg_cid, inspect_map, ps_lines, ps_rc=0):
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                ci_dir = root / "ci_dir"
                ci_dir.mkdir()
                ops_log = root / "docker_ops.jsonl"
                fake_docker = root / "docker"
                fake_docker.write_text(
                    f'''#!{sys.executable}
import json, sys
from pathlib import Path
ops = Path({str(ops_log)!r})
args = sys.argv[1:]
with open(ops, "a", encoding="utf-8") as f:
    f.write(json.dumps(args) + "\\n")
inspect_map = {inspect_map!r}
ps_lines = {ps_lines!r}
ps_rc = {ps_rc!r}
if args[0] == "inspect":
    cid = args[-1]
    rc, out = inspect_map.get(cid, (1, "Error: No such object: " + cid))
    if rc == 0:
        print(out)
    else:
        print(out, file=sys.stderr)
    sys.exit(rc)
if args[0] == "rm":
    sys.exit(0)
if args[0] == "ps":
    if ps_rc != 0:
        print("daemon ps error", file=sys.stderr)
        sys.exit(ps_rc)
    for line in ps_lines:
        print(line)
    sys.exit(0)
sys.exit(99)
''',
                    encoding="utf-8",
                )
                fake_docker.chmod(0o700)
                harness = root / "run_cleanup.sh"
                harness.write_text(
                    f'''#!/usr/bin/env bash
set -euo pipefail
export PATH="{root}:$PATH"
ci_run_id="{run_id}"
ci_dir="{ci_dir}"
pg_cid="{case_pg_cid}"
reg_cid="{case_reg_cid}"
go_test_pid=""
cleanup_done=0
{funcs_src}
cleanup
''',
                    encoding="utf-8",
                )
                harness.chmod(0o700)
                r = subprocess.run([str(harness)], capture_output=True, text=True, check=False)
                ops = [json.loads(line) for line in ops_log.read_text().splitlines()] if ops_log.exists() else []
                rm_targets = [op[-1] for op in ops if op and op[0] == "rm"]
                return r.returncode, r.stderr, rm_targets

        # A. Empty CIDs -> zero docker rm calls (never delete by name)
        rc, _, rms = run_cleanup_case("", "", {}, [])
        self.assertEqual(rc, 0)
        self.assertEqual(rms, [])

        # B. inspect fails with daemon error -> zero docker rm calls, non-zero exit
        rc, _, rms = run_cleanup_case(pg_cid, "", {pg_cid: (1, "permission denied")}, [])
        self.assertEqual(rc, 1)
        self.assertEqual(rms, [])

        # C. inspect returns empty labels or wrong role -> zero docker rm calls, non-zero exit
        rc, _, rms = run_cleanup_case(pg_cid, "", {pg_cid: (0, f"{pg_cid}|||")}, [])
        self.assertEqual(rc, 1)
        self.assertEqual(rms, [])
        rc, _, rms = run_cleanup_case(pg_cid, "", {pg_cid: (0, f"{pg_cid}|true|{run_id}|registry")}, [])
        self.assertEqual(rc, 1)
        self.assertEqual(rms, [])

        # D. Unregistered same-label container in docker ps -> NEVER passed to docker rm
        valid_inspect = {
            pg_cid: (0, f"{pg_cid}|true|{run_id}|pg"),
            reg_cid: (0, f"{reg_cid}|true|{run_id}|registry"),
        }
        rc, _, rms = run_cleanup_case(pg_cid, reg_cid, valid_inspect, [unreg_cid])
        self.assertEqual(rc, 0)
        self.assertEqual(rms, [pg_cid, reg_cid])
        self.assertNotIn(unreg_cid, rms)

        # E. docker ps failure -> non-zero exit
        rc, _, rms = run_cleanup_case(pg_cid, reg_cid, valid_inspect, [], ps_rc=1)
        self.assertEqual(rc, 1)
        self.assertEqual(rms, [pg_cid, reg_cid])

        # F. Clean valid path -> removes only exact registered IDs, exit 0
        rc, _, rms = run_cleanup_case(pg_cid, reg_cid, valid_inspect, [])
        self.assertEqual(rc, 0)
        self.assertEqual(rms, [pg_cid, reg_cid])

    def test_term_ignoring_descendant_reaped_after_leader_exits_early(self):
        """Both SIGTERM (143) and hard-timeout (124) must SIGKILL TERM-ignoring same-group descendants."""
        for mode in ("sigterm", "timeout"):
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                state = root / "state"
                state.mkdir()
                self._write_fake_docker(root, state)
                go_bin = root / "go"
                go_bin.write_text(
                    f'''#!{sys.executable}
import os, signal, subprocess, sys, time
from pathlib import Path
state = Path({str(state)!r})
if sys.argv[1] == "list":
    print("hiops/internal/stubborn_desc")
    sys.exit(0)
if sys.argv[1] == "test":
    # Spawn a same-process-group descendant that ignores SIGTERM
    desc = subprocess.Popen(["/bin/sh", "-c", "trap '' TERM; sleep 25"])
    (state / "desc_pid.txt").write_text(str(desc.pid), encoding="utf-8")
    # Leader exits IMMEDIATELY on SIGTERM while descendant ignores TERM
    signal.signal(signal.SIGTERM, lambda s, f: os._exit(143))
    time.sleep(25)
''',
                    encoding="utf-8",
                )
                go_bin.chmod(0o700)
                audit_path = root / "audit.json"
                extra = ["--pkg-hard-timeout", "0.6"] if mode == "timeout" else None
                proc = subprocess.Popen(
                    self._base_cmd(1, audit_path=audit_path, extra_wrapper_args=extra),
                    env=self._base_env(root),
                    stdout=subprocess.PIPE,
                    stderr=subprocess.PIPE,
                    text=True,
                )
                deadline = time.monotonic() + 10.0
                while time.monotonic() < deadline and not (state / "desc_pid.txt").exists():
                    time.sleep(0.05)
                self.assertTrue((state / "desc_pid.txt").exists())
                desc_pid = int((state / "desc_pid.txt").read_text().strip())
                time.sleep(0.15)

                if mode == "sigterm":
                    proc.send_signal(signal.SIGTERM)
                _, stderr = proc.communicate(timeout=15)
                expected_rc = 143 if mode == "sigterm" else 124
                self.assertEqual(proc.returncode, expected_rc, f"mode={mode} stderr={stderr}")

                alive = True
                try:
                    os.kill(desc_pid, 0)
                except ProcessLookupError:
                    alive = False
                self.assertFalse(alive, f"mode={mode}: TERM-ignoring descendant pid {desc_pid} survived")
                audit = json.loads(audit_path.read_text(encoding="utf-8"))
                self.assertEqual(audit["cleanup"]["residual_dbs"], [])
                self.assertEqual(audit["cleanup"]["cleanup_errors"], [])

    def test_sigterm_during_go_list_enumeration_reaps_group_and_exits_143(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import os, signal, subprocess, sys, time
from pathlib import Path
state = Path({str(state)!r})
if sys.argv[1] == "list":
    desc = subprocess.Popen(["/bin/sh", "-c", "trap '' TERM; sleep 25"])
    (state / "list_desc.txt").write_text(str(desc.pid), encoding="utf-8")
    signal.signal(signal.SIGTERM, lambda s, f: os._exit(143))
    time.sleep(25)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            audit_path = root / "audit.json"
            proc = subprocess.Popen(
                self._base_cmd(1, audit_path=audit_path),
                env=self._base_env(root),
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            deadline = time.monotonic() + 10.0
            while time.monotonic() < deadline and not (state / "list_desc.txt").exists():
                time.sleep(0.05)
            self.assertTrue((state / "list_desc.txt").exists())
            desc_pid = int((state / "list_desc.txt").read_text().strip())
            time.sleep(0.1)
            proc.send_signal(signal.SIGTERM)
            _, stderr = proc.communicate(timeout=15)
            self.assertEqual(proc.returncode, 143, stderr)
            alive = True
            try:
                os.kill(desc_pid, 0)
            except ProcessLookupError:
                alive = False
            self.assertFalse(alive, f"go list descendant pid {desc_pid} survived SIGTERM")
            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertEqual(audit["cleanup"]["created_dbs"], [])
            self.assertEqual(audit["cleanup"]["residual_dbs"], [])

    def test_stdout_redacts_secrets_and_distinguishes_skip_observability(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import json, sys
args = sys.argv[1:]
if args[0] == "list":
    print("hiops/internal/skip_visibility_pkg")
    sys.exit(0)
if "-json" in args:
    print(json.dumps({{"Action": "output", "Package": "hiops/internal/skip_visibility_pkg", "Output": "postgres://hiops_ci:url_secret_77@127.0.0.1:54399/db password=kv_secret_88\\n"}}))
    print(json.dumps({{"Action": "pass", "Package": "hiops/internal/skip_visibility_pkg", "Test": "TestTop"}}))
    print(json.dumps({{"Action": "skip", "Package": "hiops/internal/skip_visibility_pkg", "Test": "TestTop/sub_skip"}}))
    print(json.dumps({{"Action": "pass", "Package": "hiops/internal/skip_visibility_pkg"}}))
    sys.exit(0)
if "-v" in args:
    print("url=postgres://hiops_ci:url_secret_77@127.0.0.1:54399/db password=kv_secret_88 password='quoted secret 99'")
    print("--- PASS: TestTop (0.01s)")
    print("    --- SKIP: TestTop/sub_skip (0.00s)")
    print("ok\\thiops/internal/skip_visibility_pkg\\t0.010s")
    sys.exit(0)
# Non-verbose passing mode hides subtest skips
print("ok\\thiops/internal/skip_visibility_pkg\\t0.010s")
sys.exit(0)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)

            # 1. Non-verbose mode: subtest_skip MUST be None (not falsely 0)
            a_quiet = root / "a_quiet.json"
            res_q = subprocess.run(
                self._base_cmd(1, audit_path=a_quiet, go_args=["-p", "1", "-count=1", "./..."]),
                env=self._base_env(root), capture_output=True, text=True, check=False,
            )
            self.assertEqual(res_q.returncode, 0, res_q.stderr)
            aq = json.loads(a_quiet.read_text(encoding="utf-8"))
            self.assertFalse(aq["totals"]["subtest_skip_observable"])
            self.assertIsNone(aq["totals"]["subtest_skip"])
            self.assertIsNone(aq["totals"]["top_skip"])

            # 2. -v mode: redacts URL & KV secrets from stdout AND reports subtest_skip == 1
            a_v = root / "a_v.json"
            res_v = subprocess.run(
                self._base_cmd(1, audit_path=a_v, go_args=["-p", "1", "-count=1", "-v", "./..."]),
                env=self._base_env(root), capture_output=True, text=True, check=False,
            )
            self.assertEqual(res_v.returncode, 0, res_v.stderr)
            for secret in ("url_secret_77", "kv_secret_88", "quoted secret 99"):
                self.assertNotIn(secret, res_v.stdout)
                self.assertNotIn(secret, res_v.stderr)
            av = json.loads(a_v.read_text(encoding="utf-8"))
            self.assertTrue(av["totals"]["subtest_skip_observable"])
            self.assertEqual(av["totals"]["subtest_skip"], 1)
            self.assertEqual(av["totals"]["top_skip"], 0)

            # 3. -json mode: redacts secrets, preserves valid JSON per line, AND counts subtest_skip == 1
            a_j = root / "a_j.json"
            res_j = subprocess.run(
                self._base_cmd(1, audit_path=a_j, go_args=["-p", "1", "-count=1", "-json", "./..."]),
                env=self._base_env(root), capture_output=True, text=True, check=False,
            )
            self.assertEqual(res_j.returncode, 0, res_j.stderr)
            self.assertNotIn("url_secret_77", res_j.stdout)
            self.assertNotIn("kv_secret_88", res_j.stdout)
            json_lines = [ln for ln in res_j.stdout.splitlines() if ln.strip()]
            self.assertGreater(len(json_lines), 0)
            for ln in json_lines:
                parsed_ev = json.loads(ln)
                self.assertIsInstance(parsed_ev, dict)
            aj = json.loads(a_j.read_text(encoding="utf-8"))
            self.assertTrue(aj["totals"]["subtest_skip_observable"])
            self.assertEqual(aj["totals"]["subtest_skip"], 1)
            self.assertEqual(aj["totals"]["top_pass"], 1)

    def test_sigterm_reaps_child_process_group_before_dropping_dbs(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import os, subprocess, sys, time
from pathlib import Path
state = Path({str(state)!r})
if sys.argv[1] == "list":
    print("hiops/internal/slow_a")
    print("hiops/internal/slow_b")
    sys.exit(0)
if sys.argv[1] == "test":
    pkg = sys.argv[-1].rsplit("/", 1)[-1]
    grand = subprocess.Popen(["sleep", "30"])
    (state / f"pids_{{pkg}}.txt").write_text(f"{{os.getpid()}} {{grand.pid}}\\n", encoding="utf-8")
    time.sleep(30)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            audit_path = root / "audit.json"
            proc = subprocess.Popen(
                self._base_cmd(2, audit_path=audit_path),
                env=self._base_env(root),
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            deadline = time.monotonic() + 10.0
            while time.monotonic() < deadline:
                if (state / "pids_slow_a.txt").exists() and (state / "pids_slow_b.txt").exists():
                    break
                time.sleep(0.05)
            self.assertTrue((state / "pids_slow_a.txt").exists())
            self.assertTrue((state / "pids_slow_b.txt").exists())

            pids = []
            for fn in ("pids_slow_a.txt", "pids_slow_b.txt"):
                pids.extend(int(x) for x in (state / fn).read_text().split())

            proc.send_signal(signal.SIGTERM)
            _, stderr = proc.communicate(timeout=15)
            self.assertEqual(proc.returncode, 128 + signal.SIGTERM, stderr)

            for pid in pids:
                alive = True
                try:
                    os.kill(pid, 0)
                except ProcessLookupError:
                    alive = False
                self.assertFalse(alive, f"child/grandchild pid {pid} survived SIGTERM")

            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertEqual(audit["signal_received"], signal.SIGTERM)
            self.assertEqual(audit["cleanup"]["residual_dbs"], [])
            self.assertEqual(audit["cleanup"]["cleanup_errors"], [])
            self.assertEqual(len(audit["cleanup"]["created_dbs"]), 2)

    def test_template_flag_strict_pg_bool_parsing_and_zero_drop_requests(self):
        # 1. Direct strict boolean parser checks
        for raw, expected in (("true", True), ("t", True), ("false", False), ("f", False)):
            val, err = ci_pg_isolation.parse_pg_bool_strict(raw)
            self.assertIsNone(err, f"{raw!r} should parse cleanly")
            self.assertIs(val, expected)
        for bad in ("", "   ", "invalid", "TRUE", "FALSE", "0", "1", "yes", "no", None):
            val, err = ci_pg_isolation.parse_pg_bool_strict(bad)
            self.assertIsNone(val, f"{bad!r} must not parse as bool")
            self.assertIsNotNone(err, f"{bad!r} must return error")

        # 2. In-memory drop_registered_db matrix across all 6 boolean text forms
        cases = [
            ("true", False, 0, 1),
            ("false", True, 1, 0),
            ("t", False, 0, 1),
            ("f", True, 1, 0),
            ("invalid", False, 0, 1),
            ("", False, 0, 1),
        ]
        for flag_text, expect_ok, expect_drops, expect_errs in cases:
            mgr = ci_pg_isolation.DisposablePGManager(self.CID, self.RUN_ID, self.OWNER, self.ADDR)
            db_name = mgr.make_db_name(1)
            mgr._created_dbs[db_name] = 12345
            drop_calls = []

            def fake_psql(sql, timeout=30, _flag=flag_text, _db=db_name, _drops=drop_calls):
                if sql.startswith("SELECT"):
                    self.assertIn("datistemplate::text", sql)
                    return subprocess.CompletedProcess([], 0, f"{_db}|12345|{self.OWNER}|{_flag}\n", "")
                if sql.startswith("DROP DATABASE"):
                    _drops.append(sql)
                    return subprocess.CompletedProcess([], 0, "", "")
                raise AssertionError(f"unexpected SQL: {sql}")

            mgr._psql = fake_psql
            ok = mgr.drop_registered_db(db_name)
            self.assertIs(ok, expect_ok, f"flag={flag_text!r}")
            self.assertEqual(len(drop_calls), expect_drops, f"flag={flag_text!r} drop requests mismatch")
            self.assertEqual(len(mgr._cleanup_errors), expect_errs, f"flag={flag_text!r} error count mismatch")

        # 3. End-to-end fake-PG run: DB flipped to is_template=true mid-test is preserved with 0 DROP SQL
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import json, sys
from pathlib import Path
state = Path({str(state)!r})
if sys.argv[1] == "list":
    print("hiops/internal/tmpl_flip")
    sys.exit(0)
if sys.argv[1] == "test":
    st_file = state / "dbs.json"
    st = json.loads(st_file.read_text(encoding="utf-8"))
    for rec in st["dbs"].values():
        rec["is_template"] = True
    st_file.write_text(json.dumps(st), encoding="utf-8")
    print("ok\\thiops/internal/tmpl_flip\\t0.001s")
    sys.exit(0)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            audit_path = root / "audit.json"
            res = subprocess.run(
                self._base_cmd(1, audit_path=audit_path),
                env=self._base_env(root),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(res.returncode, 0)
            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertFalse(audit["packages"][0]["db_dropped"])
            self.assertEqual(len(audit["cleanup"]["residual_dbs"]), 1)
            self.assertTrue(audit["cleanup"]["cleanup_errors"])
            events_text = (state / "events.log").read_text(encoding="utf-8")
            self.assertNotIn("DROP DATABASE", events_text)
            final_dbs = json.loads((state / "dbs.json").read_text(encoding="utf-8"))["dbs"]
            self.assertEqual(len(final_dbs), 1)
            self.assertTrue(next(iter(final_dbs.values()))["is_template"])

    def test_enumerate_packages_separates_stderr_warning_from_stdout(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import sys
if sys.argv[1] == "list":
    patterns = sys.argv[sys.argv.index("--") + 1:]
    if "./docs/..." in patterns:
        print('go: warning: "./docs/..." matched no packages', file=sys.stderr)
    if "./tools/layoutcheck" in patterns:
        print("hiops/tools/layoutcheck")
    sys.exit(0)
if sys.argv[1] == "test":
    pkg = sys.argv[-1]
    if pkg != "hiops/tools/layoutcheck":
        print(f"unexpected package: {{pkg}}", file=sys.stderr)
        sys.exit(1)
    print("?   \\thiops/tools/layoutcheck\\t[no test files]")
    sys.exit(0)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            # 1. Valid package + unmatched pattern: matches native Go (1 pkg, 1 DB, exit 0, warning on stderr)
            audit_ok = root / "audit_ok.json"
            res_ok = subprocess.run(
                self._base_cmd(
                    1,
                    audit_path=audit_ok,
                    go_args=["-p", "1", "-count=1", "./tools/layoutcheck", "./docs/..."],
                ),
                env=self._base_env(root),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res_ok.returncode, 0, res_ok.stderr)
            self.assertIn('go: warning: "./docs/..." matched no packages', res_ok.stderr)
            self.assertNotIn("go: warning:", res_ok.stdout)
            audit = json.loads(audit_ok.read_text(encoding="utf-8"))
            self.assertEqual(audit["enumerated_packages"], ["hiops/tools/layoutcheck"])
            self.assertEqual(len(audit["cleanup"]["created_dbs"]), 1)
            self.assertEqual(audit["cleanup"]["residual_dbs"], [])
            self.assertEqual(audit["cleanup"]["cleanup_errors"], [])

            # 2. Only unmatched pattern: 0 packages on stdout -> exit 2, 0 DBs created
            (state / "events.log").unlink(missing_ok=True)
            res_empty = subprocess.run(
                self._base_cmd(1, go_args=["-p", "1", "-count=1", "./docs/..."]),
                env=self._base_env(root),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res_empty.returncode, 2)
            self.assertIn('go: warning: "./docs/..." matched no packages', res_empty.stderr)
            events_after = (state / "events.log").read_text(encoding="utf-8") if (state / "events.log").exists() else ""
            self.assertNotIn("CREATE DATABASE", events_after)

    def test_json_mode_redaction_preserves_every_json_line_and_separates_stderr(self):
        # 1. Direct unit checks on redact_output_line_bytes & redact_secrets_bytes for JSON event lines
        raw_events = [
            {"Time": "2026-12-15T00:00:00Z", "Action": "output", "Output": "    audit_test.go:7: password=MARK_END\n"},
            {"Time": "2026-12-15T00:00:00Z", "Action": "output", "Output": "postgres://u:MARK_URL@fixture.invalid/db password=MARK_KV\n"},
            {"Time": "2026-12-15T00:00:00Z", "Action": "output", "Output": "中文 \"dsn\": password='MARK_SQ' password=\"MARK_DQ\"\n"},
            {"Time": "2026-12-15T00:00:00Z", "Action": "output", "Output": "trailing_no_newline password=MARK_NONL"},
        ]
        for ev in raw_events:
            raw_line = (json.dumps(ev, ensure_ascii=False) + "\n").encode("utf-8")
            for fn in (
                lambda b: ci_pg_isolation.redact_output_line_bytes(b, json_enabled=True),
                ci_pg_isolation.redact_secrets_bytes,
            ):
                redacted = fn(raw_line)
                for marker in (b"MARK_END", b"MARK_URL", b"MARK_KV", b"MARK_SQ", b"MARK_DQ", b"MARK_NONL"):
                    self.assertNotIn(marker, redacted)
                decoded = json.loads(redacted.decode("utf-8"))
                self.assertEqual(decoded["Action"], "output")
                self.assertIn("***", decoded["Output"])

        # 2. End-to-end failing -json run with trailing KV secret, URL secret, and stderr diagnostic
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / "state"
            state.mkdir()
            self._write_fake_docker(root, state)
            go_bin = root / "go"
            go_bin.write_text(
                f'''#!{sys.executable}
import json, sys
if sys.argv[1] == "list":
    print("hiops/internal/json_redaction_pkg")
    sys.exit(0)
if sys.argv[1] == "test":
    print("stderr diagnostic password=ERR_MARK_99", file=sys.stderr)
    pkg = "hiops/internal/json_redaction_pkg"
    events = [
        {{"Action": "start", "Package": pkg}},
        {{"Action": "run", "Package": pkg, "Test": "TestSyntheticReport"}},
        {{"Action": "run", "Package": pkg, "Test": "TestSyntheticReport/some"}},
        {{"Action": "skip", "Package": pkg, "Test": "TestSyntheticReport/some"}},
        {{"Action": "run", "Package": pkg, "Test": "TestSyntheticReport/other"}},
        {{"Action": "output", "Package": pkg, "Test": "TestSyntheticReport/other", "Output": "    audit_test.go:6: postgres://fixture:URL_MARK_42@example.invalid/db\\n"}},
        {{"Action": "output", "Package": pkg, "Test": "TestSyntheticReport/other", "Output": "    audit_test.go:7: password=KV_MARK_42\\n"}},
        {{"Action": "fail", "Package": pkg, "Test": "TestSyntheticReport/other"}},
        {{"Action": "fail", "Package": pkg, "Test": "TestSyntheticReport"}},
        {{"Action": "run", "Package": pkg, "Test": "TestSyntheticSkipped"}},
        {{"Action": "skip", "Package": pkg, "Test": "TestSyntheticSkipped"}},
        {{"Action": "fail", "Package": pkg}},
    ]
    for ev in events:
        print(json.dumps(ev, separators=(",", ":")))
    sys.exit(1)
''',
                encoding="utf-8",
            )
            go_bin.chmod(0o700)
            audit_path = root / "audit.json"
            summary = root / "summary.md"
            env = self._base_env(root, {"GITHUB_STEP_SUMMARY": str(summary)})
            res = subprocess.run(
                self._base_cmd(1, audit_path=audit_path, go_args=["-p", "1", "-count=1", "-json", "./..."]),
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 1)
            lines = [ln for ln in res.stdout.splitlines() if ln.strip()]
            self.assertEqual(len(lines), 12)
            for ln in lines:
                obj = json.loads(ln)
                self.assertIsInstance(obj, dict)
            for marker in ("URL_MARK_42", "KV_MARK_42", "ERR_MARK_99", self.SECRET):
                self.assertNotIn(marker, res.stdout)
                self.assertNotIn(marker, res.stderr)
                self.assertNotIn(marker, summary.read_text(encoding="utf-8"))
            self.assertNotIn("stderr diagnostic", res.stdout)
            self.assertIn("stderr diagnostic password=***", res.stderr)
            audit = json.loads(audit_path.read_text(encoding="utf-8"))
            self.assertTrue(audit["totals"]["subtest_skip_observable"])
            self.assertEqual(audit["totals"]["top_skip"], 1)
            self.assertEqual(audit["totals"]["subtest_skip"], 1)
            self.assertEqual(audit["totals"]["top_fail"], 1)
            self.assertEqual(audit["totals"]["subtest_fail"], 1)
            self.assertEqual(audit["cleanup"]["residual_dbs"], [])
            self.assertEqual(audit["cleanup"]["cleanup_errors"], [])

    def _interrupt_create(self, scenario):
        """Release the simulated CREATE only when the launcher starts joining workers."""
        calls = []
        resume = threading.Event()
        manager = ci_pg_isolation.DisposablePGManager(self.CID, self.RUN_ID, self.OWNER, self.ADDR)
        name = manager.make_db_name(1)
        row = f"{name}|16386|{self.OWNER}|false\n"

        class HeldCreate(threading.Thread):
            def join(self, timeout=None):
                calls.append(("join", timeout))
                resume.set()
                return super().join(timeout)

        def sql(commands, timeout):
            def answer(output="", code=0):
                return subprocess.CompletedProcess([], code, output, "query failed" if code else "")

            statement = commands[0]
            if statement.startswith("CREATE DATABASE"):
                calls.append("start")
                signal.getsignal(signal.SIGTERM)(signal.SIGTERM, None)
                signal.getsignal(signal.SIGHUP)(signal.SIGHUP, None)
                if not resume.wait(3):
                    raise RuntimeError("controller did not join the worker")
                calls.append("returned")
                return answer("invalid\n" if scenario == "unknown_oid" else "16386\n")
            if "pg_catalog.pg_stat_activity" in statement:
                calls.append("probe")
                return answer("0")
            if "starts_with" in statement:
                calls.append("inventory")
                if scenario == "inventory_error":
                    return answer(code=1)
                return answer("" if scenario == "success" else row)
            if statement.startswith("SELECT"):
                calls.append("identity")
                return answer(row, int(scenario == "identity_error"))
            if statement.startswith("DROP DATABASE"):
                calls.append("drop")
                return answer()
            raise AssertionError("unexpected command")

        with tempfile.TemporaryDirectory() as tmp, \
                mock.patch.object(ci_go_test, "DisposablePGManager", return_value=manager), \
                mock.patch.object(manager, "verify_container_ownership"), \
                mock.patch.object(manager, "_psql_commands", side_effect=sql), \
                mock.patch.object(ci_go_test, "enumerate_packages", return_value=["test/a", "test/b"]), \
                mock.patch.object(threading, "Thread", HeldCreate), \
                mock.patch.object(subprocess, "Popen", side_effect=AssertionError("unexpected process")), \
                contextlib.redirect_stderr(io.StringIO()) as err:
            path = Path(tmp) / "audit.json"
            opts = dict(workers="1", container_id=self.CID, run_id=self.RUN_ID,
                        owner=self.OWNER, pg_addr=self.ADDR, audit_json=str(path))
            status = ci_go_test.run_isolated(opts, ["-p", "1", "./..."])
            audit = json.loads(path.read_text())
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertEqual((status, audit["exit_code"], audit["signal_received"]), (143, 143, 15))
        self.assertEqual(calls[:3], ["start", ("join", None), "returned"])
        self.assertEqual(calls[-1], "inventory")
        self.assertEqual(audit["completed_packages"], [])
        cleanup = audit["cleanup"]
        self.assertEqual(cleanup["attempted_dbs"], [name])
        self.assertEqual(cleanup["zero_residual_verified"], scenario == "success")
        self.assertEqual("零残留" in err.getvalue(), scenario == "success")
        if scenario != "success":
            self.assertIn("未通过核验", err.getvalue())
        return cleanup, calls

    def test_late_create_is_registered_and_dropped_before_final_audit(self):
        c, trace = self._interrupt_create("success")
        self.assertEqual(trace[3:], ["identity", "drop", "inventory"])
        self.assertEqual(c["created_dbs"], c["confirmed_dropped_dbs"])
        self.assertEqual(list(c["created_db_oids"].values()), [16386])
        self.assertEqual(c["residual_dbs"], [])
        self.assertEqual(c["cleanup_errors"], [])

    def test_late_create_unknown_oid_is_never_dropped(self):
        c, trace = self._interrupt_create("unknown_oid")
        self.assertNotIn("drop", trace)
        self.assertEqual(c["created_dbs"], [])
        self.assertEqual(c["unconfirmed_creates"], c["attempted_dbs"])
        self.assertEqual(len(c["unregistered_prefix_dbs"]), 1)

    def test_late_create_identity_failure_preserves_the_registered_oid(self):
        c, trace = self._interrupt_create("identity_error")
        self.assertNotIn("drop", trace)
        self.assertTrue(c["cleanup_errors"])
        self.assertEqual(c["residual_dbs"], c["created_dbs"])
        self.assertEqual(c["confirmed_dropped_dbs"], [])

    def test_inventory_unavailable_or_contradicting_drop_is_not_clean(self):
        for scenario in ("inventory_error", "still_present"):
            with self.subTest(scenario=scenario):
                c, trace = self._interrupt_create(scenario)
                self.assertEqual(trace.count("drop"), 1)
                self.assertTrue(c["cleanup_errors"])
                self.assertEqual(c["confirmed_dropped_dbs"], [])
                self.assertEqual(c["residual_dbs"], None if scenario == "inventory_error" else c["created_dbs"])

    def test_psql_transport_timeout_does_not_certify_an_empty_inventory(self):
        manager = ci_pg_isolation.DisposablePGManager(self.CID, self.RUN_ID, self.OWNER, self.ADDR)
        with mock.patch.object(subprocess, "run", side_effect=subprocess.TimeoutExpired("psql", 30)) as run:
            cleanup = manager.cleanup_and_verify_zero_residual()
        self.assertTrue(any("statement_timeout" in arg for arg in run.call_args.args[0]))
        self.assertIsNone(cleanup["residual_dbs"])
        self.assertFalse(cleanup["zero_residual_verified"])
        self.assertTrue(cleanup["cleanup_errors"])

    def test_shell_waits_for_child_even_on_a_second_signal(self):
        text = Path(__file__).with_name("ci").read_text()
        traps = text[text.index("reap_go_test_child()"):text.index('begin_step "start isolated temp PostgreSQL')]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            # Only the real signal / cleanup block. No Docker command may run.
            script = """set -eu
go_test_pid=""
cleanup_done=0
pg_cid=""
reg_cid=""
ci_dir=unused
ci_run_id=synthetic
docker() { test "$1" = ps && test -e finished; }
rm() { :; }
""" + traps + """
( trap 'touch stopping; while ! test -e resume && (( SECONDS < 12 )); do sleep .02; done; touch finished; exit 143' TERM
  touch ready
  while (( SECONDS < 12 )); do sleep .02; done ) &
go_test_pid=$!
wait "$go_test_pid"
"""
            with subprocess.Popen(["bash", "-c", script], cwd=root) as parent:
                try:
                    for marker, sig in (("ready", signal.SIGTERM), ("stopping", signal.SIGHUP)):
                        deadline = time.monotonic() + 5
                        while not (root / marker).exists() and time.monotonic() < deadline:
                            time.sleep(0.02)
                        self.assertTrue((root / marker).exists())
                        parent.send_signal(sig)
                    self.assertIsNone(parent.poll())
                finally:
                    (root / "resume").touch()
                    if not (root / "stopping").exists() and parent.poll() is None:
                        parent.terminate()
                self.assertEqual(parent.wait(timeout=5), 143)
                self.assertTrue((root / "finished").exists())

    def test_create_tag_is_unique_and_not_inherited_by_probes(self):
        managers = [ci_pg_isolation.DisposablePGManager(
            self.CID, "a" * 32, self.OWNER, self.ADDR
        ) for _ in range(2)]
        self.assertNotEqual(managers[0]._create_app, managers[1]._create_app)
        manager = managers[0]
        self.assertLessEqual(len(manager._create_app), 63)
        with mock.patch.object(subprocess, "run", return_value=subprocess.CompletedProcess(
                [], 0, "12345\n", "")) as run:
            self.assertTrue(manager.create_empty_db(manager.make_db_name(1)))
            manager._psql("SELECT 1")
        tag = "PGAPPNAME=" + manager._create_app
        self.assertIn(tag, run.call_args_list[0].args[0])
        self.assertNotIn(tag, run.call_args_list[1].args[0])

    def test_disconnected_create_is_observed_before_inventory_without_claiming_oid(self):
        manager = ci_pg_isolation.DisposablePGManager(self.CID, self.RUN_ID, self.OWNER, self.ADDR)
        target = manager.make_db_name(1)
        manager._attempted_dbs.add(target)
        counter = iter(["1", "0", "invalid", "0", "1", "0", "0"])
        operations = []

        def poll(sql, timeout):
            if "pg_catalog.pg_stat_activity" in sql:
                self.assertIn(f"application_name = '{manager._create_app}'", sql)
                self.assertIn("usename = current_user", sql)
                self.assertIn("datname = current_database()", sql)
                self.assertNotIn("LIKE", sql)
                self.assertNotIn("state =", sql)
                operations.append("probe")
                return subprocess.CompletedProcess([], 0, next(counter), "")
            self.assertIn("WHERE starts_with", sql)
            operations.append("inventory")
            return subprocess.CompletedProcess([], 0, f"{target}|20101|{self.OWNER}|false\n", "")

        with mock.patch.object(manager, "_psql", side_effect=poll), mock.patch.object(time, "sleep"):
            c = manager.cleanup_and_verify_zero_residual()
        self.assertEqual(operations, ["probe"] * 7 + ["inventory"])
        self.assertTrue(c["create_sessions_drained"])
        self.assertFalse(c["zero_residual_verified"])
        self.assertEqual(c["unconfirmed_creates"], [target])
        self.assertEqual(c["confirmed_dropped_dbs"], [])
        self.assertEqual(c["unregistered_prefix_dbs"], [f"{target}:20101:{self.OWNER}"])

    def test_unavailable_or_busy_session_probe_has_a_deadline_and_no_false_inventory(self):
        for code, count in ((1, ""), (0, "not-a-count"), (0, "2")):
            with self.subTest(code=code, count=count):
                m = ci_pg_isolation.DisposablePGManager(self.CID, self.RUN_ID, self.OWNER, self.ADDR)
                m._attempted_dbs.add(m.make_db_name(1))
                now = [0.0]

                def advance(seconds):
                    self.assertGreater(seconds, 0)
                    now[0] += seconds

                with mock.patch.object(time, "monotonic", side_effect=lambda: now[0]), \
                        mock.patch.object(time, "sleep", side_effect=advance), \
                        mock.patch.object(m, "_psql", return_value=subprocess.CompletedProcess(
                            [], code, count, "synthetic error")) as run:
                    c = m.cleanup_and_verify_zero_residual()
                self.assertEqual(now[0], 30.0)
                self.assertTrue(all("pg_stat_activity" in call.args[0] for call in run.call_args_list))
                self.assertFalse(c["create_sessions_drained"])
                self.assertFalse(c["zero_residual_verified"])
                self.assertIsNone(c["residual_dbs"])
                self.assertIsNone(c["unregistered_prefix_dbs"])
                self.assertTrue(c["cleanup_errors"])

    def test_confirmed_create_needs_no_session_poll(self):
        c, trace = self._interrupt_create("success")
        self.assertNotIn("probe", trace)
        self.assertIsNone(c["create_sessions_drained"])
        self.assertTrue(c["zero_residual_verified"])


if __name__ == "__main__":
    unittest.main()
