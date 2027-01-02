"""Test the embedded OCI installer using a temporary archive and a stub container runtime."""

import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import patch

SOURCE = Path(__file__).resolve().parents[1] / "backend/internal/deploy/foundation/image"
NAME = "hiops.local/product/service"
TAG = NAME + ":1"


def descriptor(data):
    return {"digest": "sha256:" + hashlib.sha256(data).hexdigest(), "size": len(data)}


class OfflineImage(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name)
        source = self.base / "files"
        source.mkdir()
        self.path = source / "image.tar.gz"
        self.package()
        self.imports = []

    def package(self, arch="arm64", compressed=True, extra=False, broken=False):
        layer = b"layer"
        config = json.dumps({"architecture": arch, "os": "linux"}).encode()
        manifest = json.dumps({"schemaVersion": 2, "config": descriptor(config), "layers": [descriptor(layer)]}).encode()
        meta = {"io.containerd.image.name": TAG, "org.opencontainers.image.ref.name": "1"}
        index = {"manifests": [{**descriptor(manifest), "annotations": meta}]}
        self.digest = descriptor(manifest)["digest"]
        self.pin = NAME + "@" + self.digest
        self.env = {"IMAGE_REF": TAG + "@" + self.digest, "HIOPS_ARTIFACT_DIR": str(self.path.parent)}
        with tarfile.open(self.path, "w:gz" if compressed else "w") as archive:
            def add(name, data):
                entry = tarfile.TarInfo(name)
                entry.size = len(data)
                archive.addfile(entry, io.BytesIO(data))
            for blob in [config, layer, manifest]:
                add("blobs/sha256/" + descriptor(blob)["digest"][7:],
                    bytes(len(config)) if broken and blob == config else blob)
            add("index.json", json.dumps(index).encode())
            add("oci-layout", b'{"imageLayoutVersion":"1.0.0"}')
            if extra:
                add("manifest.json", b'[{"RepoTags":["hiops.local/other:1"]}]')

    def invoke(self, script, refs=(), ready=True):
        def output(cmd, **_):
            if cmd[0].endswith("/crictl"):
                return json.dumps({"images": [{"repoTags": [TAG], "repoDigests": [self.pin]}] if ready else []})
            return "".join(f"{name} manifest {digest}\n" for name, digest in
                           (self.refs() if self.imports else refs))

        def consume(cmd, *, stdin, check):
            self.assertEqual(cmd[-1], "-")
            self.assertIn("--digests", cmd)
            self.assertIn("linux/arm64", cmd)
            self.assertTrue(check)
            self.imports.append(stdin.read())

        code = (SOURCE / "common.py").read_text() + "\n" + (SOURCE / script).read_text()
        code = code.replace("/opt/hiops/kubernetes", str(self.base))
        with patch.dict(os.environ, self.env), patch("platform.machine", return_value="aarch64"), \
             patch.object(subprocess, "check_output", side_effect=output), \
             patch.object(subprocess, "run", side_effect=consume):
            exec(compile(code, script, "exec"), {})

    def refs(self):
        return [(TAG, self.digest), (self.pin, self.digest)]

    def test_stream_gzip_into_ctr(self):
        self.invoke("install.py")
        self.assertEqual(self.imports, [gzip.decompress(self.path.read_bytes())])
        self.assertEqual([self.path], list(self.path.parent.iterdir()))

    def test_tar_without_filename_assumption(self):
        self.package(compressed=False)
        self.invoke("install.py")
        self.assertEqual(self.imports, [self.path.read_bytes()])

    def test_confirm_both_names_and_reuse(self):
        self.invoke("install.py", self.refs())
        self.invoke("check.py", self.refs())
        with self.assertRaisesRegex(SystemExit, "缺少镜像"):
            self.invoke("check.py", self.refs()[:1])
        with self.assertRaisesRegex(SystemExit, "运行时"):
            self.invoke("check.py", self.refs(), False)
        self.assertFalse(self.imports)

    def test_refuse_unexpected_media_or_tag_replacement(self):
        other = "sha256:" + "b" * 64
        with self.assertRaisesRegex(SystemExit, "同名镜像"):
            self.invoke("install.py", [(TAG, other)])
        self.env["IMAGE_REF"] = TAG + "@" + other
        with self.assertRaisesRegex(SystemExit, "声明摘要"):
            self.invoke("install.py")
        self.env["IMAGE_REF"] = TAG + "x@" + self.digest
        with self.assertRaisesRegex(SystemExit, "标签"):
            self.invoke("install.py")
        self.assertFalse(self.imports)

    def test_check_platform_and_metadata_before_any_import(self):
        for spec, issue in [({"arch": "amd64"}, "架构"), ({"extra": True}, "标签"), ({"broken": True}, "描述")]:
            with self.subTest(spec=spec):
                self.package(**spec)
                with self.assertRaisesRegex(SystemExit, issue):
                    self.invoke("install.py")
                self.assertFalse(self.imports)


if __name__ == "__main__":
    unittest.main()
