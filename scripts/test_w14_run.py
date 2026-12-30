"""Regression tests for scripts/w14/run, menu_test.go.in and walk.cjs.
Run: python3 -B scripts/test_w14_run.py
"""
import importlib.machinery
import importlib.util
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

SCRIPTS_DIR = Path(__file__).resolve().parent
W14_DIR = SCRIPTS_DIR / "w14"


def load_w14_run():
    loader = importlib.machinery.SourceFileLoader("w14_run", str(W14_DIR / "run"))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    mod = importlib.util.module_from_spec(spec)
    loader.exec_module(mod)
    return mod


class W14RunTest(unittest.TestCase):
    def setUp(self):
        self.mod = load_w14_run()

    def test_runtime_forwards_chrome_args_and_isolates_env(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            src = root / "src"
            temp = root / "temp"
            pw = root / "pw"
            chrome = root / "chrome"
            src.mkdir()
            temp.mkdir()
            pw.mkdir()
            (pw / "index.js").write_text("", encoding="utf-8")
            chrome.write_text("", encoding="utf-8")

            fake_go_env = json.dumps({"GOROOT": "/usr/local/go", "GOMODCACHE": "/tmp/gomod"})
            env_patch = {
                "PATH": "/usr/bin:/bin",
                "CHROME_BIN": str(chrome),
                "CHROME_ARGS": "--headless --disable-gpu",
                "PLAYWRIGHT_MODULE": str(pw),
                "HIOPS_DATABASE_URL": "postgres://prod:secret@127.0.0.1:15452/hiops",
                "HTTP_PROXY": "http://127.0.0.1:8080",
            }
            with mock.patch.dict(os.environ, env_patch, clear=True), \
                 mock.patch.object(self.mod, "command", return_value=fake_go_env), \
                 mock.patch.object(self.mod.shutil, "which", return_value="/usr/bin/node"):
                result = self.mod.runtime(src, temp)

            self.assertEqual(result["CHROME_ARGS"], "--headless --disable-gpu")
            self.assertEqual(result["CHROME_BIN"], str(chrome.resolve()))
            self.assertEqual(result["PLAYWRIGHT_MODULE"], str(pw.resolve()))
            self.assertNotIn("HIOPS_DATABASE_URL", result)
            self.assertNotIn("HTTP_PROXY", result)

    def test_runtime_defaults_chrome_args_to_empty(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            src = root / "src"
            temp = root / "temp"
            pw = root / "pw"
            chrome = root / "chrome"
            src.mkdir()
            temp.mkdir()
            pw.mkdir()
            (pw / "index.js").write_text("", encoding="utf-8")
            chrome.write_text("", encoding="utf-8")

            fake_go_env = json.dumps({"GOROOT": "/usr/local/go", "GOMODCACHE": "/tmp/gomod"})
            env_patch = {
                "PATH": "/usr/bin:/bin",
                "CHROME_BIN": str(chrome),
                "PLAYWRIGHT_MODULE": str(pw),
            }
            with mock.patch.dict(os.environ, env_patch, clear=True), \
                 mock.patch.object(self.mod, "command", return_value=fake_go_env), \
                 mock.patch.object(self.mod.shutil, "which", return_value="/usr/bin/node"):
                result = self.mod.runtime(src, temp)

            self.assertEqual(result["CHROME_ARGS"], "")

    def test_run_case_exports_all_three_disposable_pg_dsns(self):
        captured = {}

        def fake_sp_run(cmd, *, cwd, env, timeout, stdout, stderr, start_new_session):
            captured["env"] = dict(env)
            dest = Path(env["QA_OUT"])
            (dest / "result.json").write_text(
                json.dumps({
                    "expected": 1,
                    "executed": 1,
                    "passed": 1,
                    "failed": 0,
                    "skipped": 0,
                    "pageErrors": 0,
                    "browserExit": 0,
                    "incomplete": 0,
                    "globalIssues": 0,
                }),
                encoding="utf-8",
            )
            stdout.write(b"=== RUN   TestW14FreshMenus\n--- PASS: TestW14FreshMenus (0.10s)\nPASS\n")
            return mock.Mock(returncode=0)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            work = root / "work"
            out = root / "out"
            (work / "src").mkdir(parents=True)
            out.mkdir()
            base_env = {"PATH": "/usr/bin:/bin", "CHROME_ARGS": "--headless --disable-gpu"}

            with mock.patch.object(self.mod, "database", return_value=("127.0.0.1:34567", "16.16")), \
                 mock.patch.object(self.mod.sp, "run", side_effect=fake_sp_run), \
                 mock.patch.object(self.mod, "cleanup_children", return_value=True), \
                 mock.patch.object(self.mod, "cleaned", return_value=True):
                item = self.mod.run_case("menus", work, out, base_env, "postgres:16")

            self.assertEqual(item["result"], "PASS")
            dsn = captured["env"]["HIOPS_TEST_DATABASE_URL"]
            self.assertRegex(dsn, r"^postgres://qw14:[0-9a-f]{48}@127\.0\.0\.1:34567/qw14\?sslmode=disable$")
            self.assertEqual(captured["env"]["HIOPS_TEST_CATALOG_DSN"], dsn)
            self.assertEqual(captured["env"]["HIOPS_TEST_RELEASE_DSN"], dsn)
            self.assertEqual(captured["env"]["CHROME_ARGS"], "--headless --disable-gpu")

    def test_menu_overlay_compiles_against_current_app(self):
        with tempfile.TemporaryDirectory() as tmp:
            proc = self.mod.compile_menu(SCRIPTS_DIR.parent, Path(tmp), os.environ)
            self.assertEqual(proc.returncode, 0, proc.stdout)

    def test_menu_test_overlay_forwards_chrome_args(self):
        src = (W14_DIR / "menu_test.go.in").read_text(encoding="utf-8")
        self.assertIn('"CHROME_BIN", "CHROME_ARGS", "PLAYWRIGHT_MODULE"', src)


if __name__ == "__main__":
    unittest.main()
