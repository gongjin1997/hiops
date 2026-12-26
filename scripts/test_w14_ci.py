"""Regression tests for W14 standalone required CI gate (report.py --strict-pass, scripts/ci --only w14, ci.yml).
Run: python3 -B scripts/test_w14_ci.py
"""
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

SCRIPTS_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPTS_DIR.parent
W14_DIR = SCRIPTS_DIR / "w14"


def load_report_module():
    spec = importlib.util.spec_from_file_location("w14_report", W14_DIR / "report.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def write_evidence_fixture(root: Path, mutate=None):
    """Build a complete, valid, SHA256SUMS-signed W14 evidence folder, optionally mutated before signing."""
    menus = root / "menus"
    shots = menus / "shots"
    shots.mkdir(parents=True)

    viewports = [[1280, 720], [1366, 768], [1536, 864], [1920, 1080]]
    admin_keys = ["overview", "system.oplogs"]
    read_keys = ["overview"]
    profiles = [
        {
            "role": "admin",
            "username": "admin",
            "selected": list(admin_keys),
            "count": {"top": 2, "children": 1, "leaves": len(admin_keys)},
            "access": {"platformAdmin": True, "level": "admin"},
        },
        {
            "role": "read",
            "username": "inspection",
            "selected": list(read_keys),
            "count": {"top": 1, "children": 0, "leaves": len(read_keys)},
            "access": {"platformAdmin": False, "level": "read"},
        },
    ]

    rows = []
    for prof in profiles:
        for key in prof["selected"]:
            for width, height in viewports:
                shot_name = f"{prof['role']}-{key}-{width}.jpg"
                shot_bytes = b"\xff\xd8\xff\xe0" + f"{prof['role']}:{key}:{width}".encode("utf-8") + b"\xff\xd9"
                (shots / shot_name).write_bytes(shot_bytes)
                rows.append({
                    "role": prof["role"],
                    "key": key,
                    "name": key,
                    "width": width,
                    "height": height,
                    "route": f"/console/env/main/{key}",
                    "ms": 120,
                    "requests": [],
                    "pageErrors": [],
                    "console": [],
                    "actions": [],
                    "hits": [],
                    "issues": [],
                    "shot": f"shots/{shot_name}",
                    "shotSha256": hashlib.sha256(shot_bytes).hexdigest(),
                })

    total = len(rows)
    result = {
        "expected": total,
        "executed": total,
        "passed": total,
        "failed": 0,
        "skipped": 0,
        "pageErrors": 0,
        "browserExit": 0,
        "counts": {},
        "globalIssues": 0,
        "incomplete": 0,
        "browser": "159.0.8154.6",
        "started": "2026-12-18T00:00:00Z",
        "seconds": 12.3,
        "viewports": viewports,
        "filter": [],
    }
    issues = {"global": [], "incomplete": [], "findings": []}
    summary = {
        "commit": "a" * 40,
        "tree": "b" * 40,
        "started": "2026-12-18T00:00:00Z",
        "finished": "2026-12-18T00:01:00Z",
        "elapsedSeconds": 60.0,
        "role": "all",
        "only": "",
        "ruleChecks": {"passed": 89},
        "childrenClean": True,
        "tempClean": True,
        "sourceUnchanged": True,
        "verifiedScreens": total,
        "exit": 0,
        "menus": {
            "result": "PASS",
            "exit": 0,
            "pg": "16.16 (Debian 16.16-1.pgdg13+1)",
            "pgBind": "127.0.0.1:34567",
            "expected": total,
            "executed": total,
            "passed": total,
            "failed": 0,
            "skipped": 0,
            "pageErrors": 0,
            "browserExit": 0,
            "screens": total,
            "cleanup": {"children": True, "database": True, "privateState": True},
        },
    }

    if mutate is not None:
        mutate(summary, profiles, rows, result, issues, shots)

    (root / "summary.json").write_text(json.dumps(summary, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    (menus / "profiles.json").write_text(json.dumps(profiles, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    (menus / "matrix.json").write_text(json.dumps(rows, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    (menus / "result.json").write_text(json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    (menus / "issues.json").write_text(json.dumps(issues, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    checksum_lines = []
    for p in sorted(root.rglob("*")):
        if p.is_file() and p.name != "SHA256SUMS":
            digest = hashlib.sha256(p.read_bytes()).hexdigest()
            checksum_lines.append(f"{digest}  {p.relative_to(root).as_posix()}\n")
    (root / "SHA256SUMS").write_text("".join(checksum_lines), encoding="utf-8")


class W14StrictPassTest(unittest.TestCase):
    def setUp(self):
        self.report = load_report_module()

    def test_strict_pass_succeeds_for_complete_green_pg16_run(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            write_evidence_fixture(root)
            checked, total, passed = self.report.strict_pass(root)
            self.assertGreater(checked, total)
            self.assertEqual(total, 12)
            self.assertEqual(passed, 12)

    def test_strict_pass_reports_blocked_run_before_reading_menu_files(self):
        for result, message in [
            ({"exit": 2}, "规则自测未通过"),
            ({"exit": 2, "ruleChecks": {"passed": 1}}, "菜单检查未启动"),
        ]:
            with self.subTest(message=message), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                data = json.dumps(result).encode()
                (root / "summary.json").write_bytes(data)
                (root / "SHA256SUMS").write_text(f"{hashlib.sha256(data).hexdigest()}  summary.json\n")
                with self.assertRaisesRegex(ValueError, message):
                    self.report.strict_pass(root)

    def test_strict_pass_rejects_non_pg16(self):
        def mutate(summary, *_):
            summary["menus"]["pg"] = "15.8 (Debian)"

        with tempfile.TemporaryDirectory() as tmp:
            write_evidence_fixture(Path(tmp), mutate)
            with self.assertRaisesRegex(ValueError, "PostgreSQL 16"):
                self.report.strict_pass(Path(tmp))

    def test_strict_pass_rejects_partial_role_or_only_filter(self):
        for label, mutate in [
            ("role=admin", lambda s, *_: s.update(role="admin")),
            ("only=overview", lambda s, *_: s.update(only="overview")),
            ("result.filter", lambda _s, _p, _r, res, *_: res.update(filter=["overview"])),
        ]:
            with self.subTest(label), tempfile.TemporaryDirectory() as tmp:
                write_evidence_fixture(Path(tmp), mutate)
                with self.assertRaises(ValueError):
                    self.report.strict_pass(Path(tmp))

    def test_strict_pass_rejects_missing_read_profile(self):
        def mutate(summary, profiles, rows, result, _issues, shots):
            profiles[:] = [p for p in profiles if p["role"] != "read"]
            rows[:] = [r for r in rows if r["role"] != "read"]
            for f in list(shots.glob("read-*.jpg")):
                f.unlink()
            result["expected"] = result["executed"] = result["passed"] = len(rows)
            summary["menus"]["expected"] = summary["menus"]["executed"] = summary["menus"]["passed"] = len(rows)
            summary["menus"]["screens"] = summary["verifiedScreens"] = len(rows)

        with tempfile.TemporaryDirectory() as tmp:
            write_evidence_fixture(Path(tmp), mutate)
            with self.assertRaisesRegex(ValueError, "权限组合"):
                self.report.strict_pass(Path(tmp))

    def test_strict_pass_rejects_skipped_page_for_role(self):
        def mutate(_summary, profiles, *_):
            profiles[0]["count"]["leaves"] = 3  # selected only has 2 -> 1 page skipped

        with tempfile.TemporaryDirectory() as tmp:
            write_evidence_fixture(Path(tmp), mutate)
            with self.assertRaisesRegex(ValueError, "漏跑|跳过"):
                self.report.strict_pass(Path(tmp))

    def test_strict_pass_rejects_missing_viewport(self):
        def mutate(_summary, _profiles, _rows, result, *_):
            result["viewports"] = [[1280, 720], [1366, 768], [1536, 864]]

        with tempfile.TemporaryDirectory() as tmp:
            write_evidence_fixture(Path(tmp), mutate)
            with self.assertRaisesRegex(ValueError, "四档视口"):
                self.report.strict_pass(Path(tmp))

    def test_strict_pass_rejects_mask_or_screenshot_failure(self):
        def mutate(summary, _profiles, rows, result, issues, _shots):
            rows[0]["actions"] = ["screenshot"]
            rows[0]["issues"] = ["screenshot"]
            result["failed"] = 1
            result["passed"] -= 1
            result["incomplete"] = 1
            result["browserExit"] = 2
            issues["incomplete"] = [{"where": "admin-1280/overview", "message": "Highlight mask error"}]
            summary["exit"] = 2
            summary["menus"]["result"] = "BLOCKED"

        with tempfile.TemporaryDirectory() as tmp:
            write_evidence_fixture(Path(tmp), mutate)
            with self.assertRaises(ValueError):
                self.report.strict_pass(Path(tmp))

    def test_strict_pass_rejects_not_settled_and_page_errors(self):
        for label, mutate in [
            ("notSettled", lambda _s, _p, rows, *_r: rows[0]["actions"].append("notSettled")),
            ("pageError", lambda _s, _p, rows, res, *_: (rows[0]["pageErrors"].append("ReferenceError"), res.update(pageErrors=1))),
            ("consoleError", lambda _s, _p, rows, *_r: rows[0]["console"].append("Failed to load resource")),
            ("finding", lambda s, _p, rows, res, iss, _sh: (
                rows[0]["issues"].append("englishWord"),
                res.update(failed=1, passed=res["passed"] - 1),
                iss["findings"].append({"role": "admin", "key": "overview", "width": 1280, "issues": ["englishWord"]}),
                s.update(exit=1),
                s["menus"].update(result="FINDINGS"),
            )),
        ]:
            with self.subTest(label), tempfile.TemporaryDirectory() as tmp:
                write_evidence_fixture(Path(tmp), mutate)
                with self.assertRaises(ValueError):
                    self.report.strict_pass(Path(tmp))

    def test_strict_pass_rejects_tampered_checksum(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            write_evidence_fixture(root)
            shot = next((root / "menus" / "shots").glob("*.jpg"))
            shot.write_bytes(shot.read_bytes() + b"tampered")
            with self.assertRaises(ValueError):
                self.report.strict_pass(root)


class W14CIEntryAndWorkflowTest(unittest.TestCase):
    def run_ci(self, args, extra_env=None):
        env = dict(os.environ)
        env.pop("W14_ROLE", None)
        env.pop("W14_ONLY", None)
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            ["bash", str(SCRIPTS_DIR / "ci"), *args],
            cwd=str(REPO_ROOT),
            env=env,
            capture_output=True,
            text=True,
        )

    def test_ci_rejects_w14_skip_and_subset_overrides(self):
        for label, args, env_over in [
            ("W14_ONLY", ["--only", "w14"], {"W14_ONLY": "overview"}),
            ("W14_ROLE=admin", ["--only", "w14"], {"W14_ROLE": "admin"}),
            ("quick", ["--only", "w14", "--quick"], None),
            ("shard", ["--only", "w14", "--shard", "1/2"], None),
        ]:
            with self.subTest(label):
                proc = self.run_ci(args, env_over)
                self.assertEqual(proc.returncode, 2, proc.stderr)
                self.assertIn("FAIL:", proc.stderr)

    def test_ci_workflow_defines_required_standalone_w14_job(self):
        wf = (REPO_ROOT / ".github" / "workflows" / "ci.yml").read_text(encoding="utf-8")
        m = re.search(r"(?ms)^  w14:\n(.*?)(?=^  [a-zA-Z0-9_-]+:\n|\Z)", wf)
        self.assertIsNotNone(m, "ci.yml must define standalone w14 job")
        block = m.group(1)
        self.assertNotIn("continue-on-error", block)
        self.assertIsNone(re.search(r"(?m)^    if:", block), "w14 job must not have a job-level skip condition")
        self.assertIn("runs-on: ubuntu-latest", block)
        self.assertIn("./scripts/ci --only w14", block)
        self.assertIn("go mod download", block)
        self.assertIn("docker pull postgres:16", block)
        self.assertIn("fonts-noto-cjk", block)
        self.assertNotIn("playwright@1.52.0", block, "playwright@1.52.0 fails Ubuntu 26.04 ubuntu-latest")
        self.assertIn("playwright@1.66.1", block)
        self.assertIn("PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1", block)
        self.assertIn("PLAYWRIGHT_MODULE=", block)
        self.assertIn("google-chrome", block)
        self.assertIn("--version", block)
        self.assertIn("scripts/w14/selftest.cjs", block)
        self.assertIn("upload-artifact@", block)
        step_names = re.findall(r"(?m)^      - name: (.+)$", block)
        for required_step in (
            "Install CJK fonts",
            "Pull PostgreSQL 16 image",
            "Install Playwright module",
            "Resolve runner browser and verify W14 self-test",
            "Run W14 fresh-install menu inspection",
        ):
            self.assertIn(required_step, step_names)


if __name__ == "__main__":
    unittest.main()
