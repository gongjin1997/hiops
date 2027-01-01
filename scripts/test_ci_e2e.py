"""Regression checks for scripts/ci-e2e and scripts/verify isolation & gating.
Run: python3 -B scripts/test_ci_e2e.py
"""
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
import gzip
import hashlib
import json
import os
import re
import tarfile
import stat
import subprocess
import sys
import tempfile
import threading
import unittest
import urllib.parse

SCRIPTS_DIR = Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import verify_restore_versions as vrv  # noqa: E402


class CiE2EScriptTest(unittest.TestCase):
    def test_bash_syntax_valid(self):
        for name in ("ci-e2e", "verify", "local", "package", "check-platform-upgrade"):
            proc = subprocess.run(
                ["bash", "-n", str(SCRIPTS_DIR / name)],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, f"{name}: {proc.stderr}")

    def test_local_requires_an_existing_source_and_never_follows_a_default_symlink(self):
        with tempfile.TemporaryDirectory() as tmp:
            state = Path(tmp)
            docker = state / "docker"
            docker.write_text("#!/bin/sh\nexit 1\n")
            docker.chmod(0o700)
            env = {"PATH": tmp + os.pathsep + os.environ["PATH"], "HIOPS_STATE_DIR": tmp}
            for source, message in ((str(state / "missing"), "HIOPS_DELIVERY_KIT_ROOT"), ("", "符号链接")):
                if not source:
                    (state / "delivery-source").symlink_to(state)
                proc = subprocess.run([SCRIPTS_DIR / "local", "start"], capture_output=True, text=True,
                                      env=dict(env, HIOPS_DELIVERY_KIT_ROOT=source))
                self.assertEqual(proc.returncode, 2)
                self.assertIn(message, proc.stderr)
            self.assertFalse((state / "missing").exists())

    def test_package_version_and_existing_outputs_are_checked_before_build(self):
        package = str(SCRIPTS_DIR / "package")
        with tempfile.TemporaryDirectory() as d:
            out = Path(d)
            for version in ("0.0.0", "0.0.0.0", "0.09.0", "0.9", "0.9.0.00", "0.9.1000", "0.9.0.0.1", "../0.9.0"):
                with self.subTest(version=version):
                    proc = subprocess.run([package, d, version], capture_output=True, timeout=5)
                    self.assertEqual(proc.returncode, 2)
            env = dict(os.environ)
            env.pop("HIOPS_VERSION", None)
            self.assertEqual(subprocess.run([package, d], env=env, capture_output=True, timeout=5).returncode, 2)
            target = out / "hiops-99.0.0-linux-amd64.tar.gz"
            self.assertEqual(subprocess.run([package, str(target), "99.0.1"], capture_output=True, timeout=5).returncode, 2)
            manifest = out / "release.json"
            manifest.write_text("existing")
            env["candidate"] = "9.9.9.9"
            for version, release in (("99.0.1", "99.0.1.0"), ("0.1.2.3", "0.1.2.3"), ("999.999.999.999", "999.999.999.999")):
                proc = subprocess.run([package, d, version], env=env, capture_output=True, text=True, timeout=5)
                self.assertEqual(proc.returncode, 1)
                self.assertIn("拒绝覆盖", proc.stderr)
                self.assertIn(f"清单版本 {release}", proc.stdout)
            self.assertEqual(manifest.read_text(), "existing")
            self.assertEqual(list(out.iterdir()), [manifest])

    def test_package_from_linked_worktree_has_committed_revision_and_manifest(self):
        # 最小 Go 工程真实交叉编译，前端用空任务，检查交付清单和文档随包分发。
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            src, tree, out = (root / name for name in ("src", "tree", "out"))

            def write(file, data):
                path = src / file
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(data)
                return path

            write("scripts/package", (SCRIPTS_DIR / "package").read_text()).chmod(0o700)
            for name in ("local", "backup", "restore", "restore-host-content", "content-queries.sh"):
                write("scripts/" + name, name)
            for name in ("用户手册", "交付清单格式", "运维手册", "接口文档", "开发指南", "配置说明", "架构", "architecture/overview"):
                write("docs/" + name + ".md", name)
            write("docs/发行包使用.md", "[交付清单](交付清单格式.md)")
            license_path = "backend/internal/deploy/foundation/redis/LICENSE"
            license_body = (SCRIPTS_DIR.parent / license_path).read_bytes()
            write(license_path, license_body.decode())
            write("backend/go.mod", "module hiops\n\ngo 1.26.0\n")
            write("backend/internal/httpx/info.go", "package httpx\nvar BuildTime, BuildVersion string\n")
            write("backend/tools/genapitypes/main.go", 'package main\nimport "fmt"\nfunc main(){fmt.Println("{}")}')
            for name in ("hiops", "hiops-agent", "hiops-upgrader"):
                write("backend/cmd/" + name + "/main.go", '''package main
import ("fmt"; "hiops/internal/httpx")
func main(){
    fmt.Println("程序版本:", httpx.BuildVersion)
    fmt.Println("构建时间:", httpx.BuildTime)
    fmt.Println("数据库结构版本: v1")
    fmt.Println("  --config file")
}''')
            write("npm", "#!/bin/sh\nexit 0\n").chmod(0o700)
            git = ["git", "-C", src]
            subprocess.run(git + ["init", "-q"], check=True)
            subprocess.run(git + ["add", "."], check=True)
            subprocess.run(git + ["-c", "user.name=test", "-c", "user.email=test@example.org",
                                  "commit", "-qm", "fixture", "--no-gpg-sign"], check=True)
            subprocess.run(git + ["worktree", "add", "-q", "--detach", tree], check=True)
            commit = subprocess.check_output(git + ["rev-parse", "HEAD"]).strip()
            env = dict(os.environ, PATH=str(src) + os.pathsep + os.environ["PATH"], candidate="9.9.9.9")
            proc = subprocess.run([tree / "scripts/package", out, "1.2.3"], cwd=tree, env=env,
                                  text=True, capture_output=True, timeout=300)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            manifest = json.loads((out / "release.json").read_bytes())
            self.assertEqual(manifest["version"], "1.2.3.0")
            archive = out / "hiops-1.2.3-linux-amd64.tar.gz"
            self.assertEqual(hashlib.sha256(archive.read_bytes()).hexdigest(), manifest["sha256"])
            with tarfile.open(archive) as bundle:
                self.assertEqual(bundle.extractfile("hiops/REVISION").read().strip(), commit)
                self.assertEqual(bundle.extractfile("hiops/licenses/open-hand-middleware.txt").read(), license_body)
                self.assertEqual(bundle.extractfile("hiops/docs/交付清单格式.md").read().decode(), "交付清单格式")
                self.assertIn("(docs/交付清单格式.md)", bundle.extractfile("hiops/README.md").read().decode())
                binary = bundle.extractfile("hiops/bin/hiops").read()
                self.assertEqual(hashlib.sha256(binary).hexdigest(), manifest["binarySha256"])

    def test_platform_upgrade_rejects_untrusted_digest_before_startup(self):
        with tempfile.TemporaryDirectory() as d:
            archive = Path(d) / "hiops-0.9.0-linux-amd64.tar.gz"
            archive.write_bytes(b"untrusted")
            proc = subprocess.run([str(SCRIPTS_DIR / "check-platform-upgrade"), str(archive), "0" * 64],
                                  capture_output=True, text=True, timeout=5)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("摘要不符", proc.stderr)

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
        self.assertIn('if ! all_go_pkgs_raw="$(go -C backend list ./...)"; then', src)
        # Must unset HIOPS_TEST_COLLECTION_GIB for all non-jobsapi packages and scope =1 strictly to jobsapi/test
        self.assertIn('collection_gib_pkg="hiops/internal/ops/jobsapi/test"', src)
        self.assertIn("-u HIOPS_TEST_COLLECTION_GIB", src)
        self.assertIn('HIOPS_TEST_COLLECTION_GIB=1 \\\n go -C backend test -p 1 -race -count=2 -timeout=45m -json "$collection_gib_pkg" >> "$verify_dir/go.jsonl"', src)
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

    def test_check_environment_asserts_array_field_errors_and_dedup(self):
        src = (SCRIPTS_DIR / "check-environment.mjs").read_text(encoding="utf-8")
        self.assertIn("Array.isArray(emptyNodesErr?.error?.details?.fields)", src)
        self.assertIn('f?.field === "nodeIds"', src)
        self.assertIn("reqBody.nodeIds = [n.id, n.id]", src)
        self.assertIn("assert.equal(batch.nodes.length, 1", src)
        fixture = (SCRIPTS_DIR / "fixtures" / "instance.mjs").read_text(encoding="utf-8")
        self.assertIn("[...new Set(input.nodeIds)].sort()", fixture)

    def test_verify_places_recovery_between_environment_and_rollout(self):
        src = (SCRIPTS_DIR / "verify").read_text(encoding="utf-8")
        idx_environment = src.index("node scripts/check-environment.mjs")
        idx_recovery = src.index("node scripts/check-recovery.mjs")
        idx_rollout = src.index("node scripts/check-rollout.mjs")
        self.assertLess(idx_environment, idx_recovery)
        self.assertLess(idx_recovery, idx_rollout)

    def test_new_console_tracks_library_and_schedule_tabs(self):
        src = (SCRIPTS_DIR / "check-new-console.cjs").read_text(encoding="utf-8")
        self.assertIn('tabPage("deploy.templates", "groups", "组合模板"', src)
        self.assertIn('tabPage("deploy.templates", "components", "步骤组件"', src)
        self.assertIn('tabPage("deploy.workflows", "schedules", "定时任务"', src)
        self.assertIn('leaf("upstreams", "上游服务"', src)
        self.assertIn('assert.equal(items.flatMap((g) => g.children ?? []).length, 38, "二级菜单数量")', src)

    def test_console_paths_follow_current_routes_without_changing_menu_keys(self):
        # No running server or Playwright needed. Read the independent browser expectations.
        raw = subprocess.check_output([
            "node", "-e",
            "console.log(JSON.stringify(require('./check-new-console.cjs').expectedMenus('/console/env/test')))",
        ], cwd=SCRIPTS_DIR, text=True)
        menus = json.loads(raw)
        expected = {
            "delivery.versions": "delivery/versions",
            "config.masterdata": "config/master-data", "config.dictionaries": "config/dictionary",
            "ops.command": "ops/commands", "ops.records": "ops/runs", "ops.software": "ops/packages",
            "system.menus": "navigation", "system.oplogs": "operation-log",
        }
        children = {c["key"]: c for m in menus for c in m.get("children", [])}
        self.assertEqual(len(menus), 10)
        self.assertEqual(len(children), 38)
        self.assertEqual([k for k in children if k.startswith("deploy.")],
                         ["deploy.templates", "deploy.workflows", "deploy.records"])
        for key, segment in expected.items():
            root = "/console/admin/" if key.startswith("system.") else "/console/env/test/"
            self.assertEqual(children[key]["path"], root + segment, key)
            self.assertEqual(children[key]["href"], root + segment, key)
        self.assertNotIn("delivery.catalog", children)
        self.assertEqual([k for k in children if k.startswith("delivery.")],
                         ["delivery.versions", "delivery.projects"])
        self.assertNotIn("release.changes", children)

    def test_verify_wires_restore_versions_and_transient_fixtures_before_backup(self):
        src = (SCRIPTS_DIR / "verify").read_text(encoding="utf-8")
        idx_staging = src.index('staging_dir=versions_dir/".staging"/"verify-transient"')
        idx_lock = src.index('lock_file=versions_dir/".locks"/f"sample-erp@{ver}"')
        idx_upload = src.index('upload_tmp=scope/".upload-verify-transient.tmp"')
        idx_backup = src.index('"$root/scripts/backup" "$verify_dir/backup"')
        idx_check = src.index('python3 "$root/scripts/verify_restore_versions.py"')
        self.assertLess(idx_upload, idx_backup)
        self.assertLess(idx_lock, idx_backup)
        self.assertLess(idx_staging, idx_backup)
        self.assertLess(idx_backup, idx_check)
        self.assertIn('--restored-origin "http://127.0.0.1:$restored_port"', src)
        self.assertIn('--repeated-origin "http://127.0.0.1:$repeated_port"', src)
        self.assertIn("'delivery_product_versions','delivery_version_artifacts'", src)


class VerifyRestoreVersionsTest(unittest.TestCase):
    def _build_fixture_tree(self, tmp: Path):
        env_hash = hashlib.sha256(b"main").hexdigest()
        pkg_bytes = gzip.compress(b"isolated software package backup verification", mtime=0)
        pkg_name = hashlib.sha512(pkg_bytes).hexdigest() + ".tar.gz"
        art_bytes = b"console inspection fixture\n"
        art_sha = hashlib.sha256(art_bytes).hexdigest()
        product = "sample-erp"
        version = "2.4.6.8"
        ver_id = "ver-sample-001"
        manifest_sha = hashlib.sha256(b"manifest-v2-sample").hexdigest()
        storage_loc = f"/host-software/versions/{product}/{version}/artifact-0"

        ver_row = {
            "id": ver_id,
            "product": product,
            "version": version,
            "status": "ready",
            "manifestSha256": manifest_sha,
        }
        art_rows = [
            {
                "id": "sample",
                "relPath": "sample.txt",
                "sha256": art_sha,
                "size": len(art_bytes),
                "storageLocation": storage_loc,
            }
        ]

        src = tmp / "source"
        restored = tmp / "restored"
        repeated = tmp / "restored-twice"

        for inst in (src, restored, repeated):
            sw = inst / "software-packages"
            (sw / env_hash).mkdir(parents=True, exist_ok=True)
            pkg = sw / env_hash / pkg_name
            pkg.write_bytes(pkg_bytes)
            pkg.chmod(0o400)
            art_path = sw / "versions" / product / version / "artifact-0"
            art_path.parent.mkdir(parents=True, exist_ok=True)
            art_path.write_bytes(art_bytes)
            art_path.chmod(0o400)

        # Transient fixtures exist ONLY on source before backup (matching host_software_packages.go:68 & import_lock.go).
        src_sw = src / "software-packages"
        (src_sw / env_hash / ".upload-verify-transient.tmp").write_bytes(b"tmp")
        (src_sw / "versions" / ".locks").mkdir(parents=True, exist_ok=True)
        (src_sw / "versions" / ".locks" / f"{product}@{version}").write_bytes(b"")
        (src_sw / "versions" / ".staging" / "verify-transient").mkdir(parents=True, exist_ok=True)
        (src_sw / "versions" / ".staging" / "verify-transient" / "partial.bin").write_bytes(b"partial")

        return {
            "src": src,
            "restored": restored,
            "repeated": repeated,
            "env_hash": env_hash,
            "pkg_name": pkg_name,
            "pkg_bytes": pkg_bytes,
            "art_bytes": art_bytes,
            "product": product,
            "version": version,
            "ver_row": ver_row,
            "art_rows": art_rows,
        }

    def _start_mock_api(self, ver_row: dict, art_rows: list[dict], *, mutate_detail=None, keep_session_after_logout=False):
        state = {"logged_in": False, "logout_called": False, "logout_csrf_ok": False, "logout_empty_body": False}
        csrf_token = "test-csrf-token-value"

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, format, *args):  # noqa: A002
                pass

            def _send(self, code: int, payload: dict | None = None, headers: list[tuple[str, str]] | None = None):
                body = json.dumps(payload).encode("utf-8") if payload is not None else b""
                self.send_response(code)
                if payload is not None:
                    self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                for k, v in (headers or []):
                    self.send_header(k, v)
                self.end_headers()
                if body:
                    self.wfile.write(body)

            def do_POST(self):
                length = int(self.headers.get("Content-Length") or "0")
                raw = self.rfile.read(length) if length > 0 else b""
                if self.path == "/api/v1/login":
                    req = json.loads(raw.decode("utf-8"))
                    if req.get("username") == "admin" and req.get("password") == "pw-test-123":
                        state["logged_in"] = True
                        self._send(
                            200,
                            {"ok": True},
                            headers=[
                                ("Set-Cookie", "hiops_session=sess-1; Path=/; HttpOnly"),
                                ("Set-Cookie", f"hiops_csrf={csrf_token}; Path=/"),
                            ],
                        )
                        return
                    self._send(401, {"error": "unauthorized"})
                    return
                if self.path == "/api/v1/logout":
                    state["logout_called"] = True
                    state["logout_csrf_ok"] = self.headers.get("X-CSRF-Token") == csrf_token
                    state["logout_empty_body"] = len(raw) == 0
                    if not state["logout_csrf_ok"] or not state["logout_empty_body"]:
                        self._send(400, {"error": "bad logout request"})
                        return
                    if not keep_session_after_logout:
                        state["logged_in"] = False
                    self._send(200, {"ok": True})
                    return
                self._send(404, {"error": "not found"})

            def do_GET(self):
                parsed = urllib.parse.urlsplit(self.path)
                if parsed.path == "/api/v1/me":
                    self._send(200 if state["logged_in"] else 401, {"user": "admin" if state["logged_in"] else None})
                    return
                if not state["logged_in"]:
                    self._send(401, {"error": "unauthorized"})
                    return
                if parsed.path in ("/api/v1/system/product-versions", "/api/v1/environments/main/product-versions"):
                    item = {
                        "id": ver_row["id"],
                        "product": ver_row["product"],
                        "version": ver_row["version"],
                        "manifestSha256": ver_row["manifestSha256"],
                    }
                    self._send(200, {"items": [item], "total": 1})
                    return
                if parsed.path == f"/api/v1/system/product-versions/{ver_row['id']}":
                    detail = {
                        "id": ver_row["id"],
                        "product": ver_row["product"],
                        "version": ver_row["version"],
                        "manifestSha256": ver_row["manifestSha256"],
                        "artifacts": [
                            {
                                "id": a["id"],
                                "path": a["relPath"],
                                "checksum_sha256": a["sha256"],
                                "size": a["size"],
                            }
                            for a in art_rows
                        ],
                    }
                    if mutate_detail:
                        mutate_detail(detail)
                    self._send(200, detail)
                    return
                self._send(404, {"error": "not found"})

        server = HTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        origin = f"http://127.0.0.1:{server.server_port}"
        return server, thread, origin, state

    def test_positive_end_to_end_fs_db_and_api(self):
        with tempfile.TemporaryDirectory() as td:
            fx = self._build_fixture_tree(Path(td))
            src_sw = fx["src"] / "software-packages"
            rest_sw = fx["restored"] / "software-packages"
            rep_sw = fx["repeated"] / "software-packages"

            vrv.verify_source_transient_fixtures_present(src_sw, 0, fx["product"], fx["version"])
            vrv.verify_source_transient_fixtures_present(src_sw, 1, fx["product"], fx["version"])
            self.assertEqual(vrv.verify_env_software_packages(src_sw, rest_sw), 1)
            self.assertEqual(vrv.verify_env_software_packages(src_sw, rep_sw, distinct_from=[rest_sw]), 1)
            vrv.verify_no_locks_or_staging(rest_sw)
            vrv.verify_no_locks_or_staging(rep_sw)

            def read_sql(_state_dir: Path, sql: str) -> str:
                if "delivery_product_versions" in sql:
                    return json.dumps(fx["ver_row"])
                if "delivery_version_artifacts" in sql:
                    return json.dumps(fx["art_rows"])
                raise AssertionError(f"unexpected sql: {sql}")

            ver, arts = vrv.verify_product_version_records_db(
                read_sql, fx["src"], [fx["restored"], fx["repeated"]], fx["product"], fx["version"]
            )
            self.assertEqual(ver, fx["ver_row"])
            self.assertEqual(arts, fx["art_rows"])

            self.assertEqual(vrv.verify_product_version_artifacts_on_disk(src_sw, rest_sw, arts), 1)
            self.assertEqual(vrv.verify_product_version_artifacts_on_disk(src_sw, rep_sw, arts, distinct_from=[rest_sw]), 1)

            server, thread, origin, state = self._start_mock_api(ver, arts)
            try:
                vrv.verify_restored_version_api(origin, "pw-test-123", ver, arts)
            finally:
                server.shutdown()
                server.server_close()
                thread.join(timeout=3)
            self.assertTrue(state["logout_called"])
            self.assertTrue(state["logout_csrf_ok"])
            self.assertTrue(state["logout_empty_body"])
            self.assertFalse(state["logged_in"])

    def test_negative_env_package_missing_tampered_or_hardlinked(self):
        with tempfile.TemporaryDirectory() as td:
            fx = self._build_fixture_tree(Path(td))
            src_sw = fx["src"] / "software-packages"
            rest_sw = fx["restored"] / "software-packages"
            pkg = rest_sw / fx["env_hash"] / fx["pkg_name"]

            # 1-byte tamper -> SHA-512 mismatch
            pkg.chmod(0o600)
            pkg.write_bytes(fx["pkg_bytes"][:-1] + bytes([fx["pkg_bytes"][-1] ^ 0x01]))
            with self.assertRaises(AssertionError):
                vrv.verify_env_software_packages(src_sw, rest_sw)

            # Hardlink to source -> inode isolation failure
            pkg.unlink()
            os.link(src_sw / fx["env_hash"] / fx["pkg_name"], pkg)
            with self.assertRaises(AssertionError):
                vrv.verify_env_software_packages(src_sw, rest_sw)

            # Missing package -> failure
            pkg.unlink()
            with self.assertRaises(AssertionError):
                vrv.verify_env_software_packages(src_sw, rest_sw)

    def test_negative_locks_staging_upload_and_symlink_rejected(self):
        for rel_path, kind in (
            ("versions/.locks/sample-erp@2.4.6.8", "file"),
            ("versions/.locks", "dir"),
            ("versions/.staging/verify-transient/partial.bin", "file"),
            ("versions/.staging", "dir"),
            (f"{hashlib.sha256(b'main').hexdigest()}/.upload-leaked.tmp", "file"),
            (".upload-leaked.tmp", "file"),
            ("versions/sample-erp/2.4.6.8/escape-link", "symlink"),
        ):
            with self.subTest(leaked=rel_path, kind=kind), tempfile.TemporaryDirectory() as td:
                fx = self._build_fixture_tree(Path(td))
                rest_sw = fx["restored"] / "software-packages"
                target = rest_sw / rel_path
                target.parent.mkdir(parents=True, exist_ok=True)
                if kind == "dir":
                    target.mkdir(exist_ok=True)
                elif kind == "file":
                    target.write_bytes(b"leaked")
                else:
                    os.symlink("/etc/hosts", target)
                with self.assertRaises(AssertionError):
                    vrv.verify_no_locks_or_staging(rest_sw)

    def test_negative_missing_source_transient_fixtures_rejected(self):
        main_hash = hashlib.sha256(b"main").hexdigest()
        for drop_rel in (
            f"{main_hash}/.upload-verify-transient.tmp",
            "versions/.locks/sample-erp@2.4.6.8",
            "versions/.staging/verify-transient/partial.bin",
        ):
            with self.subTest(drop=drop_rel), tempfile.TemporaryDirectory() as td:
                fx = self._build_fixture_tree(Path(td))
                src_sw = fx["src"] / "software-packages"
                (src_sw / drop_rel).unlink()
                with self.assertRaises(AssertionError):
                    vrv.verify_source_transient_fixtures_present(src_sw, 1, fx["product"], fx["version"])

    def test_negative_db_record_missing_unready_or_tampered(self):
        with tempfile.TemporaryDirectory() as td:
            fx = self._build_fixture_tree(Path(td))

            # Missing version row on restored
            def missing_dst(state_dir: Path, sql: str) -> str:
                if state_dir == fx["restored"] and "delivery_product_versions" in sql:
                    return ""
                return json.dumps(fx["ver_row"] if "delivery_product_versions" in sql else fx["art_rows"])

            with self.assertRaises(AssertionError):
                vrv.verify_product_version_records_db(missing_dst, fx["src"], [fx["restored"]], fx["product"], fx["version"])

            # Non-ready status
            bad_ver = dict(fx["ver_row"], status="importing")
            with self.assertRaises(AssertionError):
                vrv.verify_product_version_records_db(
                    lambda _d, sql: json.dumps(bad_ver if "delivery_product_versions" in sql else fx["art_rows"]),
                    fx["src"],
                    [fx["restored"]],
                    fx["product"],
                    fx["version"],
                )

            # Tampered manifest_sha256 on restored
            def tampered_manifest(state_dir: Path, sql: str) -> str:
                if "delivery_product_versions" in sql:
                    row = dict(fx["ver_row"], manifestSha256="0" * 64) if state_dir == fx["restored"] else fx["ver_row"]
                    return json.dumps(row)
                return json.dumps(fx["art_rows"])

            with self.assertRaises(AssertionError):
                vrv.verify_product_version_records_db(tampered_manifest, fx["src"], [fx["restored"]], fx["product"], fx["version"])

            # A ready version must have a local file for every artifact
            bad_arts = [dict(fx["art_rows"][0], storageLocation=" ")]
            with self.assertRaises(AssertionError):
                vrv.verify_product_version_records_db(
                    lambda _d, sql: json.dumps(fx["ver_row"] if "delivery_product_versions" in sql else bad_arts),
                    fx["src"],
                    [fx["restored"]],
                    fx["product"],
                    fx["version"],
                )

    def test_negative_version_artifact_disk_tampered_hardlinked_or_unsafe_path(self):
        with tempfile.TemporaryDirectory() as td:
            fx = self._build_fixture_tree(Path(td))
            src_sw = fx["src"] / "software-packages"
            rest_sw = fx["restored"] / "software-packages"
            art_file = rest_sw / "versions" / fx["product"] / fx["version"] / "artifact-0"

            # 1-byte tamper -> SHA-256 mismatch
            art_file.chmod(0o600)
            art_file.write_bytes(fx["art_bytes"][:-1] + b"X")
            with self.assertRaises(AssertionError):
                vrv.verify_product_version_artifacts_on_disk(src_sw, rest_sw, fx["art_rows"])

            # Hardlink to source -> inode isolation failure
            art_file.unlink()
            os.link(src_sw / "versions" / fx["product"] / fx["version"] / "artifact-0", art_file)
            with self.assertRaises(AssertionError):
                vrv.verify_product_version_artifacts_on_disk(src_sw, rest_sw, fx["art_rows"])

            # Unreadable file (when non-root)
            art_file.unlink()
            art_file.write_bytes(fx["art_bytes"])
            if os.geteuid() != 0:
                art_file.chmod(0o000)
                try:
                    with self.assertRaises(AssertionError):
                        vrv.verify_product_version_artifacts_on_disk(src_sw, rest_sw, fx["art_rows"])
                finally:
                    art_file.chmod(0o600)

            # Unsafe storage_location paths
            for bad_loc in (
                "/etc/passwd",
                "/host-software/versions/../../etc/passwd",
                "/host-software/versions/.locks/sample-erp@2.4.6.8",
                "/host-software/versions/.staging/x/sample.txt",
                "/host-software/other/sample.txt",
            ):
                with self.subTest(bad_loc=bad_loc), self.assertRaises(AssertionError):
                    vrv.host_path_for_storage_location(rest_sw, bad_loc)

    def test_negative_api_non_loopback_tampered_digest_and_stuck_session(self):
        with tempfile.TemporaryDirectory() as td:
            fx = self._build_fixture_tree(Path(td))
            ver, arts = fx["ver_row"], fx["art_rows"]

            # Non-loopback rejected before any network call
            with self.assertRaises(AssertionError):
                vrv.verify_restored_version_api("http://example.com:17880", "pw-test-123", ver, arts)

            # The API must return the digest but never expose an internal storage path.
            for patch in ({"checksum_sha256": "f" * 64}, {"storageLocation": arts[0]["storageLocation"]}):
                server, thread, origin, state = self._start_mock_api(
                    ver, arts, mutate_detail=lambda d: d["artifacts"][0].update(patch)
                )
                try:
                    with self.assertRaises(AssertionError):
                        vrv.verify_restored_version_api(origin, "pw-test-123", ver, arts)
                finally:
                    server.shutdown()
                    server.server_close()
                    thread.join(timeout=3)
                self.assertTrue(state["logout_called"], "logout must still run on API mismatch")
                self.assertFalse(state["logged_in"])

            # Session still active after logout -> rejected
            server2, thread2, origin2, _ = self._start_mock_api(ver, arts, keep_session_after_logout=True)
            try:
                with self.assertRaises(AssertionError):
                    vrv.verify_restored_version_api(origin2, "pw-test-123", ver, arts)
            finally:
                server2.shutdown()
                server2.server_close()
                thread2.join(timeout=3)

    def test_container_readability_positive_and_negative(self):
        with tempfile.TemporaryDirectory() as td:
            fx = self._build_fixture_tree(Path(td))
            restored = fx["restored"]
            arts = fx["art_rows"]
            stamp = vrv.instance_stamp(restored)
            orig_check_output = vrv.subprocess.check_output

            def fake_ok(cmd, text=True):
                if cmd[:2] == ["docker", "inspect"]:
                    return stamp + "\n"
                if cmd[:2] == ["docker", "exec"]:
                    self.assertEqual(cmd[2], "hiops-web-" + stamp)
                    self.assertEqual(cmd[-1], arts[0]["storageLocation"])
                    return f"{arts[0]['sha256']}  {arts[0]['storageLocation']}\n"
                raise AssertionError(f"unexpected cmd: {cmd}")

            def fake_wrong_label(cmd, text=True):
                if cmd[:2] == ["docker", "inspect"]:
                    return "deadbeef0000\n"
                raise AssertionError(f"unexpected cmd: {cmd}")

            def fake_wrong_sha(cmd, text=True):
                if cmd[:2] == ["docker", "inspect"]:
                    return stamp + "\n"
                return f"{'0' * 64}  {arts[0]['storageLocation']}\n"

            try:
                vrv.subprocess.check_output = fake_ok
                vrv.verify_container_artifact_readability(restored, arts)

                vrv.subprocess.check_output = fake_wrong_label
                with self.assertRaises(AssertionError):
                    vrv.verify_container_artifact_readability(restored, arts)

                vrv.subprocess.check_output = fake_wrong_sha
                with self.assertRaises(AssertionError):
                    vrv.verify_container_artifact_readability(restored, arts)
            finally:
                vrv.subprocess.check_output = orig_check_output


if __name__ == "__main__":
    unittest.main()
