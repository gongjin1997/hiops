"""Regression checks for scripts/ci-e2e and scripts/verify isolation & gating.
Run: python3 -B scripts/test_ci_e2e.py
"""
from pathlib import Path
import os
import re
import stat
import subprocess
import tempfile
import unittest

SCRIPTS_DIR = Path(__file__).resolve().parent


class CiE2EScriptTest(unittest.TestCase):
    def test_bash_syntax_valid(self):
        for name in ("ci-e2e", "verify"):
            proc = subprocess.run(
                ["bash", "-n", str(SCRIPTS_DIR / name)],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, f"{name}: {proc.stderr}")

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

    def test_verify_scopes_collection_gib_and_checks_go_list_exit(self):
        src = (SCRIPTS_DIR / "verify").read_text(encoding="utf-8")
        # Must not hide go list failure behind process substitution
        self.assertNotIn("< <(go list", src)
        self.assertIn('if ! all_go_pkgs_raw="$(go list ./...)"; then', src)
        # Must unset HIOPS_TEST_COLLECTION_GIB for all non-jobsapi packages and scope =1 strictly to jobsapi/test
        self.assertIn('collection_gib_pkg="hiops/internal/ops/jobsapi/test"', src)
        self.assertIn("-u HIOPS_TEST_COLLECTION_GIB", src)
        self.assertIn('HIOPS_TEST_COLLECTION_GIB=1 \\\n go test -p 1 -race -count=2 -timeout=45m -json "$collection_gib_pkg" >> "$verify_dir/go.jsonl"', src)
        # Must preserve strict zero-skip and double-run assertions
        self.assertIn("assert all(x['Action']=='pass' for x in cases)", src)
        self.assertIn("assert runs and all(n==2 for n in runs.values())", src)

    def test_verify_package_split_aborts_when_go_list_fails(self):
        src = (SCRIPTS_DIR / "verify").read_text(encoding="utf-8")
        start = src.index('collection_gib_pkg="hiops/internal/ops/jobsapi/test"')
        end = src.index("print_go_failures()")
        snippet = "set -euo pipefail\n" + src[start:end] + 'echo "OK:${#other_go_pkgs[@]}:$total_go_pkgs"\n'
        with tempfile.TemporaryDirectory() as tmp:
            fake_go = Path(tmp) / "go"
            # Negative case: go list prints partial packages then fails with exit 1
            fake_go.write_text("#!/usr/bin/env bash\necho hiops/internal/ops/jobsapi/test\necho hiops/internal/conf/test\nexit 1\n")
            fake_go.chmod(fake_go.stat().st_mode | stat.S_IXUSR)
            env = {**os.environ, "PATH": f"{tmp}:{os.environ.get('PATH', '')}"}
            bad = subprocess.run(["bash", "-c", snippet], capture_output=True, text=True, env=env, check=False)
            self.assertNotEqual(bad.returncode, 0, "split guard must fail when go list exits non-zero")
            self.assertIn("go list ./... failed", bad.stderr)

            # Positive case: go list succeeds with both packages
            fake_go.write_text("#!/usr/bin/env bash\necho hiops/internal/ops/jobsapi/test\necho hiops/internal/conf/test\nexit 0\n")
            good = subprocess.run(["bash", "-c", snippet], capture_output=True, text=True, env=env, check=False)
            self.assertEqual(good.returncode, 0, good.stderr)
            self.assertEqual(good.stdout.strip(), "OK:1:2")

    def test_check_changes_asserts_array_field_errors_and_dedup(self):
        src = (SCRIPTS_DIR / "check-changes.mjs").read_text(encoding="utf-8")
        self.assertIn("Array.isArray(emptyNodesErr?.error?.details?.fields)", src)
        self.assertIn('f?.field === "nodeIds"', src)
        self.assertIn("reqBody.nodeIds = [n.id, n.id]", src)
        self.assertIn("assert.equal(batch.nodes.length, 1", src)
        z7 = (SCRIPTS_DIR / "fixtures" / "z7.mjs").read_text(encoding="utf-8")
        self.assertIn("[...new Set(input.nodeIds)].sort()", z7)

    def test_verify_places_recovery_between_changes_and_rollout(self):
        src = (SCRIPTS_DIR / "verify").read_text(encoding="utf-8")
        idx_changes = src.index("node scripts/check-changes.mjs")
        idx_recovery = src.index("node scripts/check-recovery.mjs")
        idx_rollout = src.index("node scripts/check-rollout.mjs")
        self.assertLess(idx_changes, idx_recovery)
        self.assertLess(idx_recovery, idx_rollout)

    def test_check_new_console_tracks_deploy_rungroups_and_44_submenus(self):
        src = (SCRIPTS_DIR / "check-new-console.cjs").read_text(encoding="utf-8")
        self.assertIn('leaf("rungroups", "运行分组"', src)
        self.assertIn('apiPath: "run-groups", route: "run-groups"', src)
        self.assertIn('assert.equal(items.flatMap((g) => g.children ?? []).length, 44, "二级菜单数量")', src)


if __name__ == "__main__":
    unittest.main()
