"""Test the actual node installer with local archives and isolated directories."""
from pathlib import Path
import hashlib
import io
import os
import socket
import tarfile
import tempfile
import unittest
from unittest import mock


class InstallerTest(unittest.TestCase):
    def setUp(self):
        code = Path(__file__).resolve().parents[1] / "backend/internal/deploy/foundation/binary"
        self.ns = {}
        for name in ("common.py", "install.py"):
            path = code / name
            exec(compile(path.read_text(), str(path), "exec"), self.ns)
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.addCleanup(os.umask, os.umask(0o077))
        self.root = Path(tmp.name).resolve()
        self.dest = self.root / "orders"
        self.media("bin/server")
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            self.settings = {"engine": "test", "port": sock.getsockname()[1]}
        self.starts = []

    def media(self, name, data=b"example", kind=tarfile.REGTYPE, instance="a" * 32):
        stream = io.BytesIO()
        with tarfile.open(fileobj=stream, mode="w:gz") as pack:
            item = tarfile.TarInfo(name)
            item.type = kind
            item.linkname = "elsewhere" if kind == tarfile.SYMTYPE else ""
            item.mode = 0o755
            item.size = len(data)
            pack.addfile(item, io.BytesIO(data))
        body = stream.getvalue()
        line = hashlib.sha256(body).hexdigest() + "  server.tar.gz\n"
        folder = self.root / instance / hashlib.sha256(line.encode()).hexdigest()
        folder.mkdir(parents=True, exist_ok=True)
        self.package = folder / "server.tar.gz"
        self.package.write_bytes(body)
        self.env = {"INSTANCE_ID": instance, "HIOPS_ARTIFACT_DIR": str(folder)}

    def install(self):
        def initialize(stage, target, settings):
            self.assertEqual(self.ns["program"](stage / "program", "server").read_bytes(), b"example")
            (stage / "data").write_text("init")

        with mock.patch.dict(os.environ, self.env, clear=True):
            self.ns["install"](self.dest, self.settings, initialize, self.starts.append)

    def test_repeat_requires_same_identity_and_keeps_data(self):
        self.install()
        runtime = self.dest / "instance"
        data = runtime / "data"
        data.write_text("kept")
        self.install()
        self.assertEqual(self.starts, [runtime, runtime])
        self.assertEqual(self.ns["managed_runtime"](self.dest, "test", self.settings["port"]), runtime)
        with self.assertRaisesRegex(SystemExit, "类型或服务端口"):
            self.ns["managed_runtime"](self.dest, "other", self.settings["port"])
        self.media("bin/server", instance="b" * 32)
        with self.assertRaisesRegex(SystemExit, "不属于"):
            self.install()
        self.media("bin/server", b"other")
        with self.assertRaisesRegex(SystemExit, "不属于"):
            self.install()
        self.assertEqual(data.read_text(), "kept")
        self.assertEqual(len(self.starts), 2)

    def test_unknown_directory_or_busy_port_is_not_claimed(self):
        with socket.socket() as busy:
            busy.bind(("127.0.0.1", self.settings["port"]))
            with self.assertRaisesRegex(SystemExit, "占用"):
                self.install()
            self.assertFalse(self.dest.exists())
        self.dest.mkdir()
        with self.assertRaisesRegex(SystemExit, "未登记"):
            self.install()
        self.assertEqual(list(self.dest.iterdir()), [])

    def test_restart_after_connection_close_accepts_time_wait_only(self):
        port = self.settings["port"]
        available = self.ns["available"]
        with socket.socket() as server:
            server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            server.bind(("127.0.0.1", port))
            server.listen()
            with self.assertRaisesRegex(SystemExit, "占用"):
                available(port)
            with socket.create_connection(server.getsockname(), timeout=2) as client:
                connection, _ = server.accept()
                connection.close()
                self.assertEqual(client.recv(1), b"")
        available(port)

    def test_bad_archive_cannot_activate_or_block_a_corrected_install(self):
        for name, kind in (("../outside", tarfile.REGTYPE), ("server", tarfile.SYMTYPE),
                           ("noserver", tarfile.REGTYPE)):
            with self.subTest(name=name):
                self.media(name, kind=kind)
                with self.assertRaises(SystemExit):
                    self.install()
                self.assertFalse(self.dest.exists())
                self.assertFalse(self.starts)
        self.media("bin/server")
        self.install()
        self.assertEqual(len(self.starts), 1)

    def test_changed_source_or_extra_dependency_is_refused_before_unpack(self):
        self.package.write_bytes(b"truncated")
        with self.assertRaisesRegex(SystemExit, "介质已变化"):
            self.install()
        self.media("bin/server")
        (self.package.parent / "extra.tar.gz").touch()
        with self.assertRaisesRegex(SystemExit, "介质已变化"):
            self.install()
        self.assertFalse(self.dest.exists())

    def test_official_binary_must_be_a_single_regular_file_at_the_expected_path(self):
        unpack = self.ns["unpack"]
        path = Path("bin/server")
        out = self.root / "program"
        unpack([self.package], out, path)
        self.assertEqual((out / path).read_bytes(), b"example")
        with self.assertRaisesRegex(SystemExit, "一个完整"):
            unpack([self.package, self.package], self.root / "two", path)
        with self.assertRaisesRegex(SystemExit, "未找到指定程序"):
            unpack([self.package], self.root / "wrong", Path("other"))
        self.media("bin/server", kind=tarfile.SYMTYPE)
        with self.assertRaisesRegex(SystemExit, "链接"):
            unpack([self.package], self.root / "linked", path)


if __name__ == "__main__":
    unittest.main()
