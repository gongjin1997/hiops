"""Exercise the two release examples with a local gzip stream and a stub ctr."""

import gzip
import io
import json
import os
from pathlib import Path
import runpy
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import patch

SOURCE = Path(__file__).resolve().parents[1] / "docs/examples/offline-image"
NAME = "hiops.local/product/service"
TAG = NAME + ":1"
DIGEST = "sha256:" + "a" * 64
PIN = NAME + "@" + DIGEST


class OfflineImage(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path = Path(tmp.name) / "image.tar.gz"
        with tarfile.open(self.path, "w:gz") as archive:
            meta = {"io.containerd.image.name": TAG, "org.opencontainers.image.ref.name": "1"}
            blob = json.dumps({"manifests": [{"digest": DIGEST, "annotations": meta}]}).encode()
            entry = tarfile.TarInfo("index.json")
            entry.size = len(blob)
            archive.addfile(entry, io.BytesIO(blob))
        self.imports = []
        self.env = {"IMAGE_REF": TAG + "@" + DIGEST, "HIOPS_ARTIFACT_DIR": tmp.name}

    def invoke(self, script, refs=()):
        def consume(cmd, *, stdin, check):
            self.assertEqual(cmd[-1], "-")
            self.assertIn("--digests", cmd)
            self.assertIn("linux/arm64", cmd)
            self.assertTrue(check)
            self.imports.append(stdin.read())

        table = "".join(f"{name} manifest {digest}\n" for name, digest in refs)
        with patch.dict(os.environ, self.env), patch("platform.machine", return_value="aarch64"), \
             patch.object(subprocess, "check_output", return_value=table), \
             patch.object(subprocess, "run", side_effect=consume):
            runpy.run_path(str(SOURCE / script))

    def test_stream_gzip_into_ctr(self):
        self.invoke("install.py")
        self.assertEqual(self.imports, [gzip.decompress(self.path.read_bytes())])
        self.assertEqual([self.path], list(self.path.parent.iterdir()))

    def test_confirm_both_names_and_reuse(self):
        refs = [(TAG, DIGEST), (PIN, DIGEST)]
        self.invoke("install.py", refs)
        self.invoke("check.py", refs)
        with self.assertRaisesRegex(SystemExit, "缺少镜像"):
            self.invoke("check.py", refs[:1])
        self.assertFalse(self.imports)

    def test_refuse_unexpected_media_or_tag_replacement(self):
        other = "sha256:" + "b" * 64
        with self.assertRaisesRegex(SystemExit, "同名镜像"):
            self.invoke("install.py", [(TAG, other)])
        self.env["IMAGE_REF"] = TAG + "@" + other
        with self.assertRaisesRegex(SystemExit, "声明摘要"):
            self.invoke("install.py")
        self.env["IMAGE_REF"] = TAG + "x@" + DIGEST
        with self.assertRaisesRegex(SystemExit, "标签"):
            self.invoke("install.py")
        self.assertFalse(self.imports)


if __name__ == "__main__":
    unittest.main()
