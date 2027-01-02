"""Small synthetic archives exercise the offline Kubernetes builder in CI."""
import hashlib
import io
import json
from pathlib import Path
import runpy
import tarfile
import tempfile
import unittest
from unittest.mock import patch


media = runpy.run_path(str(Path(__file__).with_name("kubernetes-media")))
sha = lambda data: hashlib.sha256(data).hexdigest()


class KubernetesMediaTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def test_pins_and_missing_runtime(self):
        for arch in media["PLATFORMS"]:
            sources = media["sources"](arch)
            self.assertEqual(set(sources), {"kubernetes-server", "etcd", "crictl", "runc", "cni-plugins",
                                           "containerd-static", "coredns"})
            for url, digest in sources.values():
                self.assertIn(arch, url)
                self.assertRegex(digest, r"^[0-9a-f]{64}$")
            with self.assertRaisesRegex(ValueError, "SHA-256"):
                media["build"](self.root, arch, self.root, "cc")
            self.assertFalse(list(self.root.iterdir()))

    def test_architecture_and_members(self):
        file = self.root / "program"
        file.write_bytes(b"\x7fELF\x02\x01" + bytes(12) + b"\x3e" + bytes(45))
        media["elf"](file, "amd64")
        with self.assertRaisesRegex(ValueError, "arm64"):
            media["elf"](file, "arm64")
        data = io.BytesIO()
        with tarfile.open(fileobj=data, mode="w:gz") as tar:
            node = tarfile.TarInfo("bin/tool")
            node.type, node.linkname = tarfile.SYMTYPE, "../program"
            tar.addfile(node)
        data.seek(0)
        with self.assertRaisesRegex(ValueError, "类型"):
            media["extract"](data, self.root, {"bin/tool": "tool"})
        self.assertFalse((self.root / "tool").is_symlink())

    @staticmethod
    def prepare(source, arch, compiler, work):
        for name in ("pause", "etcd", "coredns", "kubeadm"):
            (work / name).write_bytes(name.encode())
        for name in media["SERVER"]:
            layer = b"shared-layer"
            config = json.dumps({"architecture": arch, "os": "linux",
                                 "rootfs": {"diff_ids": ["sha256:" + sha(layer)]}}).encode()
            key = sha(config) + ".json"
            tag = f"registry.k8s.io/{name}-{arch}:v{media['VERSION']}"
            manifest = [{"Config": key, "RepoTags": [tag], "Layers": ["layer.tar"]}]
            with tarfile.open(work / (name + ".tar"), "w") as tar:
                for path, data in [("manifest.json", json.dumps(manifest).encode()), (key, config),
                                   ("layer.tar", layer if compiler != "corrupt" else b"x")]:
                    media["entry"](tar, path, io.BytesIO(data), len(data))
        return ["kubeadm"]

    def test_build_pins_the_seven_oci_images_and_deduplicates_layers(self):
        build = media["build"]
        with patch.dict(build.__globals__, {"prepare": self.prepare}):
            one = build(None, "arm64", self.root / "a", "")
            two = build(None, "arm64", self.root / "b", "")
            self.assertEqual(one.read_bytes(), two.read_bytes())
            with self.assertRaisesRegex(ValueError, "已存在"):
                build(None, "arm64", one.parent, "")
            with self.assertRaisesRegex(ValueError, "镜像层摘要"):
                build(None, "arm64", self.root / "bad", "corrupt")
            self.assertFalse(list((self.root / "bad").iterdir()))
        with tarfile.open(one) as bundle:
            lock = json.load(bundle.extractfile("manifest.json"))
            images = bundle.extractfile("images.tar").read()
            self.assertEqual(lock["files"]["images.tar"], {"bytes": str(len(images)), "sha256": sha(images)})
        with tarfile.open(fileobj=io.BytesIO(images)) as oci:
            index = json.load(oci.extractfile("index.json"))
            self.assertEqual(len(index["manifests"]), 7)
            self.assertEqual(len(lock["images"]), 7)
            self.assertEqual(oci.getnames().count("blobs/sha256/" + sha(b"shared-layer")), 1)
            for item in index["manifests"]:
                name = item["annotations"]["io.containerd.image.name"]
                self.assertTrue(name.startswith(media["PREFIX"]))
                self.assertEqual(lock["images"][name], item["digest"])
                self.assertEqual(item["platform"], {"os": "linux", "architecture": "arm64"})
                blob = oci.extractfile("blobs/sha256/" + item["digest"][7:]).read()
                self.assertEqual("sha256:" + sha(blob), item["digest"])


if __name__ == "__main__":
    unittest.main()
