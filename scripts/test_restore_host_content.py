"""The node archive contains installations. All source artifacts travel separately."""
import io
from pathlib import Path
import runpy
import subprocess
import tarfile
import tempfile
import unittest

SCRIPTS = Path(__file__).resolve().parent
restore_node = runpy.run_path(str(SCRIPTS / "restore-host-content"))["node_content"]


class RestoreHostContentTest(unittest.TestCase):
    def test_runtime_scripts(self):
        for name in ("local", "backup", "restore", "artifact-transfer"):
            self.assertEqual((SCRIPTS / name).stat().st_mode & 0o100, 0o100)
            subprocess.run(["bash", "-n", SCRIPTS / name], check=True)

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.archive = Path(tmp.name) / "node.tar"
        self.dest = Path(tmp.name) / "node"

    def write_archive(self, items):
        with tarfile.open(self.archive, "w") as tar:
            for path, kind, data in items:
                info = tarfile.TarInfo(path)
                info.type = kind
                info.mode = 0o777
                if kind == tarfile.REGTYPE:
                    info.size = len(data)
                    tar.addfile(info, io.BytesIO(data))
                else:
                    info.linkname = data
                    tar.addfile(info)

    def test_install_tree(self):
        self.write_archive([
            ("apps/db/versions/v1/software/bin/start", tarfile.REGTYPE, b"ok"),
            ("apps/db/versions/v1/software/start", tarfile.SYMTYPE, "bin/start"),
            ("apps/db/current", tarfile.SYMTYPE, "versions/v1"),
        ])
        restore_node(self.archive, self.dest)
        path = self.dest / "apps/db/current/software/start"
        self.assertEqual(path.read_bytes(), b"ok")
        self.assertEqual(path.stat().st_mode & 0o777, 0o555)
        with self.assertRaises(FileExistsError):
            restore_node(self.archive, self.dest)

    def test_invalid_archive_not_published(self):
        first = ("apps/db/versions/v1/software/file", tarfile.REGTYPE, b"x")
        for invalid in [first, ("../file", tarfile.REGTYPE, b"x"),
                        ("/file", tarfile.REGTYPE, b"x"),
                        ("apps/db/bad", tarfile.LNKTYPE, first[0]),
                        (first[0] + "/sub", tarfile.REGTYPE, b"x"),
                        ("apps/db/current", tarfile.SYMTYPE, "../bad"),
                        ("apps/db/versions/v1/software/link", tarfile.SYMTYPE, "../../bad")]:
            with self.subTest(invalid=invalid):
                self.write_archive([first, invalid])
                with self.assertRaises(ValueError):
                    restore_node(self.archive, self.dest)
                self.assertFalse(self.dest.exists())


if __name__ == "__main__":
    unittest.main()
