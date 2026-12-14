"""Regression cases for the Go log seen in the terminal and GitHub Actions."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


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
                                     "?   \thiops/ui/node_modules/flatted/golang/pkg/flatted\t[no test files]\n", 0)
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


if __name__ == "__main__":
    unittest.main()
