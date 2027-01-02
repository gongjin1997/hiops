"""Regression checks for scripts/ci-e2e and scripts/verify isolation & gating.
Run: python3 -B scripts/test_ci_e2e.py
"""
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
import hashlib
import contextlib
import io
import runpy
from unittest import mock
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


class LocalArtifactsTest(unittest.TestCase):
    def setUp(self):
        self.tools = runpy.run_path(str(SCRIPTS_DIR / "artifacts"))

    def test_resume_verifies_bytes_and_does_not_resend_prefix(self):
        body = b"\xff\xff\x00H\x00I!" + b"end"
        digest = hashlib.sha256(body).hexdigest()
        offsets = []

        def accept(method, path, data):
            if method == "POST":
                self.assertEqual(path, "/uploads")
                self.assertEqual(data, {"sizeBytes": "10", "sha256": digest})
                return {"id": "fresh", "receivedBytes": "4", "ready": False, "chunkBytes": 4}
            self.assertEqual(method, "PUT")
            offset = int(path.split("/")[-2])
            offsets.append(offset)
            self.assertEqual(data, body[offset:offset+4])
            self.assertEqual(path, f"/uploads/fresh/parts/{offset}/" + hashlib.sha256(data).hexdigest())
            return {"id": "fresh", "receivedBytes": str(offset + len(data)), "ready": offset == 8}

        client = mock.Mock()
        client.call.side_effect = accept
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            uid = self.tools["upload"](client, "/uploads", io.BytesIO(body), len(body), digest)
        self.assertEqual(uid, "fresh")
        self.assertEqual(offsets, [4, 8])
        self.assertIn("4", stderr.getvalue())

    def test_empty_upload_and_invalid_receipt(self):
        client = mock.Mock()
        client.call.return_value = {"id": "empty", "receivedBytes": "0", "ready": True, "chunkBytes": 4}
        self.assertEqual(self.tools["upload"](client, "/uploads", io.BytesIO(), 0, hashlib.sha256().hexdigest()), "empty")
        client.call.assert_called_once()
        with self.assertRaisesRegex(ValueError, "没有完整"):
            self.tools["upload"](client, "/uploads", io.BytesIO(b"x"), 1, hashlib.sha256(b"x").hexdigest())

    def test_repeat_verifies_existing_content_without_writing_or_replacing(self):
        import argparse

        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "node.jar"
            path.write_bytes(b"immutable")
            sha = hashlib.sha256(b"immutable").hexdigest()
            for package in (True, False):
                args = argparse.Namespace(name="node" if package else None, version="v1", path=path,
                                          env="dev", key=None, sha256=None, verify=True, platform=None)
                item = dict(id="existing", name="node", version="v1", filename=path.name,
                            sha256=sha, size=9)
                client = mock.Mock()
                lookup = {"items": [dict(item, fromVersion=True, id="product"), item]} if package else (
                    "9", '"' + sha + '"')
                client.call.side_effect = [lookup, None, lookup]
                with contextlib.redirect_stdout(io.StringIO()) as out:
                    self.tools["put"](client, args)
                result = json.loads(out.getvalue())
                self.assertTrue(result["reused"] and result["verified"])
                self.assertEqual(result["id" if package else "key"], "existing" if package else path.name)
                self.assertEqual(client.call.call_args.kwargs["verify"], (9, sha))
                path.write_bytes(b"different")
                with self.assertRaisesRegex(ValueError, "未上传"):
                    self.tools["put"](client, args)
                self.assertTrue(all(c.args[0] in ("GET", "HEAD") for c in client.call.call_args_list))
                path.write_bytes(b"immutable")

    def test_find_only_exact_platform_file(self):
        import argparse

        parse = self.tools["software_platform"]
        platform = parse("Kylin:V10/aarch64", "server", "SP3")
        self.assertEqual(platform, {"distribution": {"id": "kylin", "version": "V10",
                                                     "variant": "server", "build": "SP3"}, "arch": "arm64"})
        for value in ("kylin/arm64", "ubuntu:24.04/*", "linux:7/i686"):
            with self.assertRaises(ValueError):
                parse(value)
        args = argparse.Namespace(name="engine", version="v1", path=Path("db.tar"), platform=platform)
        item = dict(name="engine", version="v1", filename="db.tar", size=4, id="match", sha256="f"*64, platform=platform)
        client = mock.Mock()
        client.call.return_value = {"items": [{**item, "filename": "db.sha", "id": "dep"},
                                              {**item, "platform": parse("centos:7/amd64"), "id": "other"}, item]}
        self.assertEqual(self.tools["registered"](client, args, "/", "/", 4, "f"*64), "match")
        args.platform = None
        self.assertIsNone(self.tools["registered"](client, args, "/", "/", 4, "f"*64))

    def test_binary_pack_reproducible_and_local_only(self):
        import tarfile
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "program"
            root.mkdir()
            src = root / "server"
            src.write_bytes(b"local\x00data")
            src.chmod(0o755)
            (root / "extra").symlink_to("server")
            pack = self.tools["pack"]
            output = Path(tmp) / "db.tar.gz"
            first = pack(root, output)
            src.touch()
            second = pack(root, Path(tmp) / "second.tar.gz")
            self.assertEqual(first["sha256"], second["sha256"])
            self.assertEqual(first["expandedBytes"], "20")
            with tarfile.open(output) as f:
                self.assertTrue(f.getmember("extra").isreg())
                self.assertEqual(f.getmember("server").mode, 0o755)
                self.assertEqual(f.extractfile("extra").read(), b"local\x00data")
            with self.assertRaises(ValueError):
                pack(root, output)
            with self.assertRaises(ValueError):
                pack(root, root / "nested.tar.gz")
            (root / "outside").symlink_to(output)
            with self.assertRaises(ValueError):
                pack(root, Path(tmp) / "invalid.tar.gz")
            self.assertFalse((Path(tmp) / "invalid.tar.gz").exists())

    def test_existing_store_is_not_replaced(self):
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            (folder / "port").write_text("19002")
            client = mock.Mock()
            client.call.return_value = {"artifacts": {"storeId": "production"}, "items": []}
            with self.assertRaisesRegex(ValueError, "未更改现有选择"):
                self.tools["bind"](client, folder)
            client.call.assert_called_once_with("GET", "/system/integrations/object-stores")

    def test_local_minio_account_never_in_command_arguments(self):
        with mock.patch.object(subprocess, "run") as command:
            command.return_value.stdout = "200"
            self.tools["prepare_bucket"]("http://127.0.0.1:19002", "a" * 20, "b" * 48)
            self.assertEqual(command.call_count, 2)
            for args, options in command.call_args_list:
                self.assertNotIn("a" * 20, repr(args))
                self.assertNotIn("b" * 48, repr(args))
                self.assertIn("b" * 48, options["input"])
                self.assertIn("--noproxy", args[0])


class CiE2EScriptTest(unittest.TestCase):
    def test_bash_syntax_valid(self):
        for name in ("ci-e2e", "verify", "local", "local-minio", "package", "check-platform-upgrade"):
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
            for name in ("local", "backup", "restore", "restore-host-content", "artifact-transfer", "local-minio", "artifacts", "kubernetes-media"):
                write("scripts/" + name, name)
            for name in ("用户手册", "交付清单格式", "运维手册", "接口文档", "开发指南", "配置说明", "架构", "architecture/overview", "examples/README"):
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
                self.assertEqual(bundle.extractfile("hiops/docs/examples/README.md").read().decode(), "examples/README")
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

    def test_verify_restored_versions_after_backup(self):
        src = (SCRIPTS_DIR / "verify").read_text(encoding="utf-8")
        idx_backup = src.index('"$root/scripts/backup" "$verify_dir/backup"')
        idx_check = src.index('python3 "$root/scripts/verify_restore_versions.py"')
        self.assertLess(idx_backup, idx_check)
        self.assertIn('--restored-origin "http://127.0.0.1:$restored_port"', src)
        self.assertIn('--repeated-origin "http://127.0.0.1:$repeated_port"', src)
        self.assertIn("'delivery_product_versions','delivery_version_artifacts'", src)


class VerifyRestoreVersionsTest(unittest.TestCase):
    def _build_fixture_tree(self, tmp: Path):
        art_bytes = b"sample"
        art_sha = hashlib.sha256(art_bytes).hexdigest()
        product = "sample-erp"
        version = "2.4.6.8"
        ver_id = "ver-sample-001"
        manifest_sha = hashlib.sha256(b"manifest-v2-sample").hexdigest()
        ver_row = {
            "id": ver_id,
            "product": product,
            "version": version,
            "manifestSha256": manifest_sha,
        }
        art_rows = [
            {
                "id": "sample",
                "relPath": "sample.txt",
                "sha256": art_sha,
                "size": len(art_bytes),
                "fileId": "sample-file-id",
            }
        ]

        src = tmp / "source"
        restored = tmp / "restored"
        repeated = tmp / "restored-twice"

        return {
            "src": src, "restored": restored, "repeated": repeated,
            "product": product, "version": version, "ver_row": ver_row, "art_rows": art_rows,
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

    def test_reassemble_restored_content(self):
        digest = hashlib.sha256(b"123").hexdigest()
        rows = [("a", digest, "3", "0", "3132"), ("a", digest, "3", "1", "33"),
                ("b", hashlib.sha256(b"").hexdigest(), "0", "-", "")]
        self.assertEqual(vrv.check_file_rows(rows), 2)
        for broken in [rows[1:], rows[:1], rows[::-1], rows + [("c", digest, "3", "0", "31323334")]]:
            with self.assertRaises(AssertionError):
                vrv.check_file_rows(broken)

    def test_negative_db_record_missing_or_tampered(self):
        with tempfile.TemporaryDirectory() as td:
            fx = self._build_fixture_tree(Path(td))

            # Missing version row on restored
            def missing_dst(state_dir: Path, sql: str) -> str:
                if state_dir == fx["restored"] and "delivery_product_versions" in sql:
                    return ""
                return json.dumps(fx["ver_row"] if "delivery_product_versions" in sql else fx["art_rows"])

            with self.assertRaises(AssertionError):
                vrv.verify_product_version_records_db(missing_dst, fx["src"], [fx["restored"]], fx["product"], fx["version"])

            # Invalid version identifier
            bad_ver = dict(fx["ver_row"], id=" ")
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

            # A version must have a file reference for every artifact
            bad_arts = [dict(fx["art_rows"][0], fileId=" ")]
            with self.assertRaises(AssertionError):
                vrv.verify_product_version_records_db(
                    lambda _d, sql: json.dumps(fx["ver_row"] if "delivery_product_versions" in sql else bad_arts),
                    fx["src"],
                    [fx["restored"]],
                    fx["product"],
                    fx["version"],
                )

    def test_negative_api_non_loopback_tampered_digest_and_stuck_session(self):
        with tempfile.TemporaryDirectory() as td:
            fx = self._build_fixture_tree(Path(td))
            ver, arts = fx["ver_row"], fx["art_rows"]

            # Non-loopback rejected before any network call
            with self.assertRaises(AssertionError):
                vrv.verify_restored_version_api("http://example.com:17880", "pw-test-123", ver, arts)

            # The API must return the digest but never expose an internal storage path.
            for patch in ({"checksum_sha256": "f" * 64}, {"fileId": arts[0]["fileId"]}, {"storageLocation": "private"}):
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

if __name__ == "__main__":
    unittest.main()
