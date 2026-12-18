"""Regression checks for scripts/ci-e2e disposable PG16 3-DSN isolation.
Run: python3 -B scripts/test_ci_e2e.py
"""
from pathlib import Path
import re
import subprocess
import unittest

SCRIPTS_DIR = Path(__file__).resolve().parent


class CiE2EScriptTest(unittest.TestCase):
    def test_bash_syntax_valid(self):
        proc = subprocess.run(
            ["bash", "-n", str(SCRIPTS_DIR / "ci-e2e")],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_stage3_sets_all_three_disposable_pg_dsns(self):
        src = (SCRIPTS_DIR / "ci-e2e").read_text(encoding="utf-8")
        m = re.search(
            r'sp_dsn="postgres://hiops_sp:\$\{sp_pass\}@127\.0\.0\.1:\$\{sp_port\}/hiops_sp\?sslmode=disable"\s*\n'
            r'HIOPS_TEST_DATABASE_URL="\$sp_dsn"\s*\\\s*\n'
            r'\s*HIOPS_TEST_CATALOG_DSN="\$sp_dsn"\s*\\\s*\n'
            r'\s*HIOPS_TEST_RELEASE_DSN="\$sp_dsn"\s*\\',
            src,
        )
        self.assertIsNotNone(m, "scripts/ci-e2e stage 3 must export all three identical disposable PG16 DSNs")

    def test_never_references_fixed_site_ports(self):
        src = (SCRIPTS_DIR / "ci-e2e").read_text(encoding="utf-8")
        self.assertNotIn("15452", src)
        self.assertNotIn("17880", src)


if __name__ == "__main__":
    unittest.main()
