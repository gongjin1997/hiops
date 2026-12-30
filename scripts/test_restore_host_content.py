"""Unit and security regression tests for scripts/backup, scripts/restore, and scripts/restore-host-content.

Run: python3 -B scripts/test_restore_host_content.py
"""
import base64
import hashlib
import io
import json
import os
from pathlib import Path
import runpy
import stat
import subprocess
import tarfile
import tempfile
import unittest


SCRIPTS_DIR = Path(__file__).resolve().parent
MOD = runpy.run_path(str(SCRIPTS_DIR / "restore-host-content"))


def make_env_pkg(data: bytes) -> tuple[str, str]:
    env_hash = hashlib.sha256(b"env-main").hexdigest()
    digest = hashlib.sha512(data).hexdigest()
    return env_hash, f"{digest}.tar.gz"


def make_version_row(product: str, version: str, index: int, data: bytes) -> dict:
    return {
        "product": product,
        "version": version,
        "sha256": hashlib.sha256(data).hexdigest(),
        "sizeBytes": len(data),
        "storageLocation": f"/host-software/versions/{product}/{version}/artifact-{index}",
    }


def make_release_row(
    environment_id: str,
    artifact_id: str,
    data: bytes,
    *,
    schema: str = "env_main",
    storage_env_id: str | None = None,
    storage_prefix: str = "/host-software",
    digest_override: str | None = None,
    size_override: int | None = None,
    storage_override: str | None = None,
    has_body: bool = False,
) -> dict:
    env_hash = hashlib.sha256(environment_id.encode("utf-8")).hexdigest()
    return {
        "schema": schema,
        "storageEnvId": environment_id if storage_env_id is None else storage_env_id,
        "environmentId": environment_id,
        "id": artifact_id,
        "digest": digest_override if digest_override is not None else hashlib.sha256(data).hexdigest(),
        "sizeBytes": size_override if size_override is not None else len(data),
        "storageLocation": (
            storage_override
            if storage_override is not None
            else f"{storage_prefix}/release-artifacts/{env_hash}/{artifact_id}"
        ),
        "hasBody": has_body,
    }


def add_dir(tar: tarfile.TarFile, name: str, mode: int = 0o700) -> None:
    info = tarfile.TarInfo(name)
    info.type = tarfile.DIRTYPE
    info.mode = mode
    tar.addfile(info)


def add_file(tar: tarfile.TarFile, name: str, data: bytes, mode: int = 0o400, size: int | None = None) -> None:
    info = tarfile.TarInfo(name)
    info.type = tarfile.REGTYPE
    info.size = len(data) if size is None else size
    info.mode = mode
    tar.addfile(info, io.BytesIO(data))


def add_symlink(tar: tarfile.TarFile, name: str, target: str) -> None:
    info = tarfile.TarInfo(name)
    info.type = tarfile.SYMTYPE
    info.linkname = target
    tar.addfile(info)


def add_hardlink(tar: tarfile.TarFile, name: str, target: str) -> None:
    info = tarfile.TarInfo(name)
    info.type = tarfile.LNKTYPE
    info.linkname = target
    tar.addfile(info)


class RestoreHostContentTest(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory(prefix="hiops-restore-test-")
        self.tmp = Path(self._tmp.name)

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def test_shell_scripts_syntax_and_executable(self) -> None:
        for script in ("backup", "restore"):
            path = SCRIPTS_DIR / script
            self.assertTrue(os.access(path, os.X_OK), f"{script} must be executable")
            proc = subprocess.run(["bash", "-n", str(path)], capture_output=True, text=True, check=False)
            self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_manifest_requires_all_three_query_results(self) -> None:
        parse = MOD["parse_version_manifest_json"]
        self.assertEqual(parse("[]", "[]", "[]"), ([], [], []))
        for i in range(3):
            for value in ("", "null", "{}"):
                with self.subTest(query=i, value=value), self.assertRaises(ValueError):
                    data = ["[]", "[]", "[]"]
                    data[i] = value
                    parse(*data)

    def test_restore_environment_packages_without_product_or_release_artifacts(self) -> None:
        data = b"environment-software"
        env_hash, pkg_name = make_env_pkg(data)
        archive = self.tmp / "software.tar"
        with tarfile.open(archive, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, env_hash)
            add_file(tar, f"{env_hash}/{pkg_name}", data)
        dst = self.tmp / "packages"
        MOD["environment_packages"](archive, dst)
        MOD["db_verified_software_content"](archive, dst)
        restored = dst / env_hash / pkg_name
        self.assertEqual(restored.read_bytes(), data)
        self.assertEqual(stat.S_IMODE(restored.stat().st_mode), 0o400)
        self.assertEqual(list(dst.iterdir()), [dst / env_hash])

    def test_env_package_sha512_and_size_constraints_preserved(self) -> None:
        pkg_bytes = b"real-package-bytes"
        env_hash, pkg_name = make_env_pkg(pkg_bytes)

        # 1. Tampered SHA-512 rejected with zero target pollution.
        bad_sha_tar = self.tmp / "bad-sha512.tar"
        with tarfile.open(bad_sha_tar, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, env_hash)
            add_file(tar, f"{env_hash}/{pkg_name}", b"tampered-package!!")
        dst = self.tmp / "dst-bad-sha"
        with self.assertRaisesRegex(ValueError, "SHA-512"):
            MOD["environment_packages"](bad_sha_tar, dst)
        self.assertFalse(os.path.lexists(dst))

        # 2. Zero-byte env package rejected.
        empty_hash, empty_name = make_env_pkg(b"")
        zero_tar = self.tmp / "zero-env.tar"
        with tarfile.open(zero_tar, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, empty_hash)
            add_file(tar, f"{empty_hash}/{empty_name}", b"")
        dst2 = self.tmp / "dst-zero"
        with self.assertRaises(ValueError):
            MOD["environment_packages"](zero_tar, dst2)
        self.assertFalse(os.path.lexists(dst2))

    def test_version_slots_are_canonical_contiguous_and_local_to_each_version(self) -> None:
        parse = MOD["_parse_version_artifacts"]
        first = make_version_row("app", "1", 0, b"one")
        second = make_version_row("app", "1", 1, b"two")
        other = make_version_row("app", "2", 0, b"other")
        files, pairs = parse([second, other, first])
        self.assertEqual(pairs, {("app", "1"), ("app", "2")})
        self.assertEqual(files[Path("versions/app/1/artifact-1")]["sha256"], second["sha256"])
        for rows in ([second], [first, first], [first, make_version_row("app", "1", 2, b"gap")]):
            with self.subTest(rows=rows), self.assertRaises(ValueError):
                parse(rows)
        for name in ("artifact-00", "artifact--1", "asset-file.txt", "sub/../artifact-0",
                     "./artifact-0", "/artifact-0", "artifact-0/", "../2/artifact-0"):
            with self.subTest(name=name), self.assertRaises(ValueError):
                parse([dict(first, storageLocation="/host-software/versions/app/1/" + name)])
        with self.assertRaises(ValueError):
            parse([dict(first, storageLocation=other["storageLocation"])])

    def test_restore_ignores_transient_locks_staging_and_importing_versions(self) -> None:
        pkg_bytes = b"env-pkg-v1"
        env_hash, pkg_name = make_env_pkg(pkg_bytes)
        art1 = b"sample-erp-binary-payload-123456"
        art2 = b""  # 0-byte config artifact is valid for version artifacts
        rows = [
            make_version_row("sample-erp", "2.4.6.8", 0, art1),
            make_version_row("sample-erp", "2.4.6.8", 1, art2),
        ]
        importing = [{"product": "sample-erp", "version": "9.9.9"}]

        archive = self.tmp / "old-style-with-versions.tar"
        with tarfile.open(archive, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, env_hash)
            add_file(tar, f"{env_hash}/{pkg_name}", pkg_bytes)
            add_dir(tar, "./versions")
            add_dir(tar, "./versions/.locks")
            add_file(tar, "./versions/.locks/sample-erp@2.4.6.8", b".hiops_import_1_2_v1")
            add_dir(tar, "./versions/.staging")
            add_dir(tar, "./versions/.staging/ver123")
            add_file(tar, "./versions/.staging/ver123/partial.part", b"half-written")
            add_dir(tar, "./versions/orphan-empty")
            add_dir(tar, "./versions/sample-erp")
            add_dir(tar, "./versions/sample-erp/9.9.9")
            add_file(tar, "./versions/sample-erp/9.9.9/artifact-0", b"in-progress")
            add_dir(tar, "./versions/sample-erp/2.4.6.8")
            add_file(tar, "./versions/sample-erp/2.4.6.8/.hiops_import_100_200_v1", b"")
            add_file(tar, "./versions/sample-erp/2.4.6.8/artifact-0", art1)
            add_file(tar, "./versions/sample-erp/2.4.6.8/artifact-1", art2)

        dst = self.tmp / "dst-restored"
        MOD["environment_packages"](archive, dst)
        self.assertTrue((dst / env_hash / pkg_name).is_file())
        self.assertFalse((dst / "versions").exists())

        with self.assertRaises(ValueError):
            MOD["db_verified_software_content"](archive, dst)
        self.assertEqual(list(dst.iterdir()), [dst / env_hash])
        MOD["db_verified_software_content"](archive, dst, version_artifacts=rows[::-1], importing_versions=importing)
        f1 = dst / "versions" / "sample-erp" / "2.4.6.8" / "artifact-0"
        f2 = dst / "versions" / "sample-erp" / "2.4.6.8" / "artifact-1"
        self.assertEqual(f1.read_bytes(), art1)
        self.assertEqual(f2.read_bytes(), art2)
        self.assertEqual(stat.S_IMODE(f1.stat().st_mode), 0o400)
        self.assertEqual(stat.S_IMODE((dst / "versions" / "sample-erp" / "2.4.6.8").stat().st_mode), 0o700)
        # Excluded items must NOT exist in restored target.
        self.assertFalse((dst / "versions" / ".locks").exists())
        self.assertFalse((dst / "versions" / ".staging").exists())
        self.assertFalse((dst / "versions" / "orphan-empty").exists())
        self.assertFalse((dst / "versions" / "sample-erp" / "9.9.9").exists())
        self.assertFalse((dst / "versions" / "sample-erp" / "2.4.6.8" / ".hiops_import_100_200_v1").exists())

    def test_backup_excludes_locks_staging_uploads_and_importing_and_roundtrips(self) -> None:
        src = self.tmp / "src-store"
        src.mkdir(mode=0o700)
        pkg_bytes = b"host-pkg-payload"
        env_hash, pkg_name = make_env_pkg(pkg_bytes)
        (src / env_hash).mkdir(mode=0o700)
        (src / env_hash / pkg_name).write_bytes(pkg_bytes)
        (src / env_hash / ".upload-inflight").write_bytes(b"temp-upload")

        art = b"ready-version-artifact-content"
        row = make_version_row("demo-prod", "1.2.3", 0, art)
        importing = [{"product": "demo-prod", "version": "1.2.4"}]

        (src / "versions" / ".locks").mkdir(parents=True, mode=0o700)
        (src / "versions" / ".locks" / "demo-prod@1.2.3").write_bytes(b"lock-gen")
        (src / "versions" / ".staging" / "st1").mkdir(parents=True, mode=0o700)
        (src / "versions" / ".staging" / "st1" / "part.bin").write_bytes(b"staging")
        (src / "versions" / "empty-prod").mkdir(parents=True, mode=0o700)
        (src / "versions" / "demo-prod" / "1.2.4").mkdir(parents=True, mode=0o700)
        (src / "versions" / "demo-prod" / "1.2.4" / "artifact-0").write_bytes(b"importing")
        ready_dir = src / "versions" / "demo-prod" / "1.2.3"
        ready_dir.mkdir(parents=True, mode=0o700)
        (ready_dir / ".hiops_import_1_2_v1").write_bytes(b"")
        (ready_dir / "artifact-0").write_bytes(art)

        archive = self.tmp / "clean-backup.tar"
        MOD["backup_software_content"](src, archive, version_artifacts=[row], importing_versions=importing)
        with tarfile.open(archive) as tar:
            names = sorted(tar.getnames())
        self.assertIn(f"{env_hash}/{pkg_name}", names)
        self.assertIn("versions/demo-prod/1.2.3/artifact-0", names)
        for forbidden in (".upload-inflight", ".locks", ".staging", "1.2.4", ".hiops_import_", "empty-prod"):
            self.assertFalse(any(forbidden in n for n in names), f"unexpected {forbidden} in {names}")

        # Full round-trip restore.
        dst = self.tmp / "dst-roundtrip"
        MOD["environment_packages"](archive, dst)
        MOD["db_verified_software_content"](archive, dst, version_artifacts=[row], importing_versions=importing)
        self.assertEqual((dst / env_hash / pkg_name).read_bytes(), pkg_bytes)
        self.assertEqual((dst / "versions" / "demo-prod" / "1.2.3" / "artifact-0").read_bytes(), art)

    def test_backup_rejects_symlinks_and_corrupt_or_untracked_files(self) -> None:
        outside = self.tmp / "outside-secret.txt"
        outside.write_bytes(b"secret")
        art = b"real-artifact"
        row = make_version_row("p1", "1.0.0", 0, art)

        # 1. Symlink inside ready version dir rejected, archive not created.
        src1 = self.tmp / "src-symlink"
        vdir = src1 / "versions" / "p1" / "1.0.0"
        vdir.mkdir(parents=True, mode=0o700)
        os.symlink(outside, vdir / "artifact-0")
        out1 = self.tmp / "out1.tar"
        with self.assertRaisesRegex(ValueError, "符号链接"):
            MOD["backup_software_content"](src1, out1, version_artifacts=[row])
        self.assertFalse(out1.exists())

        # 2. Tampered SHA-256 on disk rejected.
        src2 = self.tmp / "src-tampered"
        vdir2 = src2 / "versions" / "p1" / "1.0.0"
        vdir2.mkdir(parents=True, mode=0o700)
        (vdir2 / "artifact-0").write_bytes(b"fake-artifact")
        out2 = self.tmp / "out2.tar"
        with self.assertRaisesRegex(ValueError, "SHA-256"):
            MOD["backup_software_content"](src2, out2, version_artifacts=[row])
        self.assertFalse(out2.exists())

        # 3. Missing ready artifact on disk rejected.
        src3 = self.tmp / "src-missing"
        (src3 / "versions" / "p1" / "1.0.0").mkdir(parents=True, mode=0o700)
        out3 = self.tmp / "out3.tar"
        with self.assertRaisesRegex(ValueError, "缺少"):
            MOD["backup_software_content"](src3, out3, version_artifacts=[row])
        self.assertFalse(out3.exists())

        # 4. Untracked extra file in ready dir rejected.
        src4 = self.tmp / "src-extra"
        vdir4 = src4 / "versions" / "p1" / "1.0.0"
        vdir4.mkdir(parents=True, mode=0o700)
        (vdir4 / "artifact-0").write_bytes(art)
        (vdir4 / "rogue.bin").write_bytes(b"rogue")
        out4 = self.tmp / "out4.tar"
        with self.assertRaisesRegex(ValueError, "未登记"):
            MOD["backup_software_content"](src4, out4, version_artifacts=[row])
        self.assertFalse(out4.exists())

    def test_restore_rejects_symlinks_hardlinks_traversal_duplicates_and_type_conflicts_without_polluting(self) -> None:
        art = b"artifact-ok"
        row = make_version_row("p1", "1.0.0", 0, art)

        cases = []

        # 1. Symlink in versions/.locks
        t1 = self.tmp / "sym-locks.tar"
        with tarfile.open(t1, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, "versions")
            add_dir(tar, "versions/.locks")
            add_symlink(tar, "versions/.locks/p1@1.0.0", "/etc/passwd")
        cases.append(("symlink-in-locks", t1))

        # 2. Symlink in ready version dir
        t2 = self.tmp / "sym-art.tar"
        with tarfile.open(t2, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, "versions")
            add_dir(tar, "versions/p1")
            add_dir(tar, "versions/p1/1.0.0")
            add_symlink(tar, "versions/p1/1.0.0/artifact-0", "/etc/passwd")
        cases.append(("symlink-artifact", t2))

        # 3. Hard link
        t3 = self.tmp / "hardlink.tar"
        with tarfile.open(t3, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, "versions")
            add_dir(tar, "versions/p1")
            add_dir(tar, "versions/p1/1.0.0")
            add_file(tar, "versions/p1/1.0.0/artifact-0", art)
            add_hardlink(tar, "versions/p1/1.0.0/artifact-1", "versions/p1/1.0.0/artifact-0")
        cases.append(("hardlink", t3))

        # 4. Path traversal with ..
        t4 = self.tmp / "traversal.tar"
        with tarfile.open(t4, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, "versions/p1/../../escape.bin", art)
        cases.append(("traversal", t4))

        # 5. Absolute path
        t5 = self.tmp / "absolute.tar"
        with tarfile.open(t5, "w") as tar:
            add_file(tar, "/versions/p1/1.0.0/artifact-0", art)
        cases.append(("absolute", t5))

        # 6. Duplicate entry overwriting same artifact
        t6 = self.tmp / "duplicate.tar"
        with tarfile.open(t6, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, "./versions/p1/1.0.0/artifact-0", art)
            add_file(tar, "versions/p1/1.0.0/artifact-0", b"overwritten")
        cases.append(("duplicate", t6))

        # 7. Type conflict: file where parent directory expected
        t7 = self.tmp / "type-conflict.tar"
        with tarfile.open(t7, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, "versions/p1/1.0.0", b"not-a-dir")
            add_file(tar, "versions/p1/1.0.0/artifact-0", art)
        cases.append(("type-conflict-parent-file", t7))

        # 8. Type conflict: versions itself is a regular file
        t8 = self.tmp / "versions-file.tar"
        with tarfile.open(t8, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, "versions", b"not-a-dir")
        cases.append(("type-conflict-versions-file", t8))

        for label, tar_path in cases:
            with self.subTest(case=label):
                dst = self.tmp / f"dst-{label}"
                with self.assertRaises(ValueError):
                    MOD["environment_packages"](tar_path, dst)
                self.assertFalse(os.path.lexists(dst), f"{label} polluted target")

                # The second phase also validates the archive when resuming a restore.
                dst.mkdir()
                with self.assertRaises(ValueError):
                    MOD["db_verified_software_content"](tar_path, dst, version_artifacts=[row])
                self.assertEqual(list(dst.iterdir()), [])

    def test_restore_rejects_digest_size_limit_missing_extra_and_bad_db_path_without_polluting(self) -> None:
        art1 = b"artifact-one-bytes"
        art2 = b"artifact-two-bytes"
        row1 = make_version_row("p1", "1.0.0", 0, art1)
        row2 = make_version_row("p1", "1.0.0", 1, art2)

        def fresh_pkg_dir(name: str) -> Path:
            d = self.tmp / name
            d.mkdir(mode=0o700)
            return d

        # 1. Tampered SHA-256 in archive -> restore rejects and leaves NO versions/ or staging leftovers.
        tampered_tar = self.tmp / "tampered-v.tar"
        with tarfile.open(tampered_tar, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, "versions/p1/1.0.0")
            add_file(tar, "versions/p1/1.0.0/artifact-0", b"artifact-one-BYTES")
        pkg_dir = fresh_pkg_dir("pkg-tampered")
        with self.assertRaisesRegex(ValueError, "SHA-256"):
            MOD["db_verified_software_content"](tampered_tar, pkg_dir, version_artifacts=[row1])
        self.assertEqual(list(pkg_dir.iterdir()), [])

        # 2. Size exceeds configured limit -> rejected without polluting.
        big_art = b"x" * 65
        big_row = make_version_row("p1", "1.0.0", 0, big_art)
        big_tar = self.tmp / "big-v.tar"
        with tarfile.open(big_tar, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, "versions/p1/1.0.0/artifact-0", big_art)
        pkg_dir = fresh_pkg_dir("pkg-overlimit")
        with self.assertRaisesRegex(ValueError, "限额"):
            MOD["db_verified_software_content"](big_tar, pkg_dir, version_artifacts=[big_row], max_version_bytes=64)
        self.assertEqual(list(pkg_dir.iterdir()), [])

        # 3. Missing ready artifact (DB expects row1 + row2, archive only has row1).
        missing_tar = self.tmp / "missing-v.tar"
        with tarfile.open(missing_tar, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, "versions/p1/1.0.0/artifact-0", art1)
        pkg_dir = fresh_pkg_dir("pkg-missing")
        with self.assertRaisesRegex(ValueError, "缺少"):
            MOD["db_verified_software_content"](missing_tar, pkg_dir, version_artifacts=[row1, row2])
        self.assertEqual(list(pkg_dir.iterdir()), [])

        # 4. Missing software.tar when DB has ready artifacts.
        pkg_dir = fresh_pkg_dir("pkg-no-tar")
        with self.assertRaisesRegex(ValueError, "software.tar"):
            MOD["db_verified_software_content"](None, pkg_dir, version_artifacts=[row1])
        self.assertEqual(list(pkg_dir.iterdir()), [])

        # 5. Extra untracked artifact in versions/ rejected.
        extra_tar = self.tmp / "extra-v.tar"
        with tarfile.open(extra_tar, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, "versions/p1/1.0.0/artifact-0", art1)
            add_file(tar, "versions/p1/1.0.0/rogue.bin", b"rogue")
        pkg_dir = fresh_pkg_dir("pkg-extra")
        with self.assertRaisesRegex(ValueError, "未登记"):
            MOD["db_verified_software_content"](extra_tar, pkg_dir, version_artifacts=[row1])
        self.assertEqual(list(pkg_dir.iterdir()), [])

        # 6. Invalid storageLocation in DB rejected (path escape & root-level /versions).
        for bad_loc in ("/etc/passwd", "/versions/p1/1.0.0/artifact-0", "/host-software/../versions/p1/1.0.0/artifact-0"):
            bad_loc_row = dict(row1, storageLocation=bad_loc)
            pkg_dir = fresh_pkg_dir("pkg-bad-loc-" + hashlib.sha256(bad_loc.encode()).hexdigest()[:6])
            with self.assertRaisesRegex(ValueError, "存储路径"):
                MOD["db_verified_software_content"](missing_tar, pkg_dir, version_artifacts=[bad_loc_row])
            self.assertEqual(list(pkg_dir.iterdir()), [])

        # 7. Target symlink or pre-existing versions dir rejected when replace_existing=False; symlink rejected even when replace_existing=True.
        good_tar = self.tmp / "good-v.tar"
        with tarfile.open(good_tar, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, "versions/p1/1.0.0/artifact-0", art1)
        pkg_sym = fresh_pkg_dir("pkg-sym-target")
        os.symlink(self.tmp, pkg_sym / "versions")
        with self.assertRaisesRegex(ValueError, "符号链接"):
            MOD["db_verified_software_content"](good_tar, pkg_sym, version_artifacts=[row1], replace_existing=True)

        pkg_exist = fresh_pkg_dir("pkg-exist-target")
        (pkg_exist / "versions").mkdir(mode=0o700)
        with self.assertRaises(FileExistsError):
            MOD["db_verified_software_content"](good_tar, pkg_exist, version_artifacts=[row1], replace_existing=False)
        # With replace_existing=True (resume path), atomic swap succeeds cleanly.
        MOD["db_verified_software_content"](good_tar, pkg_exist, version_artifacts=[row1], replace_existing=True)
        self.assertEqual((pkg_exist / "versions" / "p1" / "1.0.0" / "artifact-0").read_bytes(), art1)

    def test_empty_release_artifacts_dir_and_incoming_excluded_in_backup_and_restore(self) -> None:
        src = self.tmp / "src-empty-rel"
        env_hash = hashlib.sha256(b"main").hexdigest()
        (src / "release-artifacts" / env_hash).mkdir(parents=True, mode=0o700)
        (src / "release-artifacts" / env_hash / ".incoming-stale-001").write_bytes(b"partial-upload")

        archive = self.tmp / "empty-rel.tar"
        MOD["backup_software_content"](src, archive, release_artifacts=[])
        with tarfile.open(archive) as tar:
            names = tar.getnames()
        self.assertEqual(names, ["."])

        # Also accept an archive explicitly containing empty release-artifacts/<envHash>/ and .incoming-*
        partial_tar = self.tmp / "partial-rel.tar"
        with tarfile.open(partial_tar, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, "release-artifacts")
            add_dir(tar, f"release-artifacts/{env_hash}")
            add_file(tar, f"release-artifacts/{env_hash}/.incoming-001", b"partial")
        dst = self.tmp / "dst-empty-rel"
        MOD["environment_packages"](partial_tar, dst)
        MOD["db_verified_software_content"](partial_tar, dst, release_artifacts=[])
        self.assertFalse((dst / "release-artifacts").exists())

    def test_release_artifacts_backup_restore_migration_sql_and_combined_atomicity(self) -> None:
        src = self.tmp / "src-all-three"
        src.mkdir(mode=0o700)
        pkg_bytes = b"env-pkg-bytes"
        env_hash, pkg_name = make_env_pkg(pkg_bytes)
        (src / env_hash).mkdir(mode=0o700)
        (src / env_hash / pkg_name).write_bytes(pkg_bytes)

        ver_bytes = b"version-artifact-bytes"
        ver_row = make_version_row("prod-a", "1.0.0", 0, ver_bytes)
        (src / "versions" / "prod-a" / "1.0.0").mkdir(parents=True, mode=0o700)
        (src / "versions" / "prod-a" / "1.0.0" / "artifact-0").write_bytes(ver_bytes)

        rel_main = b"\x7fELF" + (b"main-release-" * 6000)
        rel_other = b"\x7fELF" + (b"other-release-" * 6000)
        h_main = hashlib.sha256(b"main").hexdigest()
        h_other = hashlib.sha256(b"env-prod").hexdigest()
        rel_rows = [
            make_release_row("main", "a1b2c3d4e5f60718293a4b5c6d7e8f90", rel_main, schema="env_main", storage_prefix="/srv/old-root/packages"),
            make_release_row("env-prod", "0f1e2d3c4b5a69788796a5b4c3d2e1f0", rel_other, schema="env_prod", storage_prefix="/host-software"),
        ]
        (src / "release-artifacts" / h_main).mkdir(parents=True, mode=0o700)
        (src / "release-artifacts" / h_main / "a1b2c3d4e5f60718293a4b5c6d7e8f90").write_bytes(rel_main)
        (src / "release-artifacts" / h_main / ".incoming-inflight").write_bytes(b"temp-bytes")
        (src / "release-artifacts" / h_other).mkdir(parents=True, mode=0o700)
        (src / "release-artifacts" / h_other / "0f1e2d3c4b5a69788796a5b4c3d2e1f0").write_bytes(rel_other)

        archive = self.tmp / "all-three.tar"
        MOD["backup_software_content"](src, archive, version_artifacts=[ver_row], release_artifacts=rel_rows)
        with tarfile.open(archive) as tar:
            names = tar.getnames()
        self.assertIn(f"release-artifacts/{h_main}/a1b2c3d4e5f60718293a4b5c6d7e8f90", names)
        self.assertIn(f"release-artifacts/{h_other}/0f1e2d3c4b5a69788796a5b4c3d2e1f0", names)
        self.assertFalse(any(".incoming-" in n for n in names))

        # Two-phase restore matching scripts/restore.
        dst = self.tmp / "dst-all-three"
        MOD["environment_packages"](archive, dst)
        self.assertTrue((dst / env_hash / pkg_name).is_file())
        self.assertFalse((dst / "versions").exists())
        self.assertFalse((dst / "release-artifacts").exists())

        with self.assertRaises(ValueError):
            MOD["db_verified_software_content"](archive, dst, version_artifacts=[ver_row])
        self.assertFalse((dst / "versions").exists())
        self.assertFalse((dst / "release-artifacts").exists())
        MOD["db_verified_software_content"](archive, dst, version_artifacts=[ver_row], release_artifacts=rel_rows)
        rf1 = dst / "release-artifacts" / h_main / "a1b2c3d4e5f60718293a4b5c6d7e8f90"
        rf2 = dst / "release-artifacts" / h_other / "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
        self.assertEqual(rf1.read_bytes(), rel_main)
        self.assertEqual(rf2.read_bytes(), rel_other)
        self.assertEqual(stat.S_IMODE(rf1.stat().st_mode), 0o400)
        self.assertEqual(stat.S_IMODE((dst / "release-artifacts" / h_main).stat().st_mode), 0o700)
        self.assertFalse((dst / "release-artifacts" / h_main / ".incoming-inflight").exists())

        # Rewrite SQL only rewrites migrated original path (/srv/old-root/packages -> /host-software),
        # passes external values purely via Base64 COPY + parameterized USING (never raw literals),
        # preserves original trigger mode ('O'/'A'/'R') and rejects abnormal trigger states ('D').
        self.assertEqual(MOD["build_release_location_rewrite_sql"]([rel_rows[1]], target_root="/host-software"), "")

        special_prefix = "/srv/ops's-host/$hiops_release_rewrite$/测试 \"100%\" ;--/pkg"
        special_row = make_release_row(
            "main", "a1b2c3d4e5f60718293a4b5c6d7e8f90", rel_main,
            schema="env_main", storage_prefix=special_prefix,
        )
        rewrite_sql = MOD["build_release_location_rewrite_sql"]([special_row, rel_rows[1]], target_root="/host-software")
        # External values MUST NOT appear as raw literals in generated SQL script.
        self.assertNotIn(special_prefix, rewrite_sql)
        self.assertNotIn("ops's-host", rewrite_sql)
        self.assertNotIn("测试", rewrite_sql)
        self.assertNotIn("a1b2c3d4e5f60718293a4b5c6d7e8f90", rewrite_sql)
        self.assertNotIn("0f1e2d3c4b5a69788796a5b4c3d2e1f0", rewrite_sql)
        # Static parameterized DO block + trigger state preservation checks.
        self.assertIn("COPY _hiops_release_rewrite_chunks (seq, chunk) FROM STDIN;", rewrite_sql)
        self.assertIn("USING rrec.new_location, rrec.id, rrec.environment_id, rrec.size_bytes, rrec.sha256, rrec.old_location;", rewrite_sql)
        self.assertIn("orig_tgenabled NOT IN ('O', 'A', 'R')", rewrite_sql)
        self.assertIn("ENABLE TRIGGER immutable_release_software_artifacts", rewrite_sql)
        self.assertIn("ENABLE ALWAYS TRIGGER immutable_release_software_artifacts", rewrite_sql)
        self.assertIn("ENABLE REPLICA TRIGGER immutable_release_software_artifacts", rewrite_sql)
        self.assertIn("post_tgenabled IS DISTINCT FROM orig_tgenabled", rewrite_sql)
        # Decode Base64 COPY payload and confirm ONLY the migrated row is present with exact fields.
        copy_start = rewrite_sql.index("COPY _hiops_release_rewrite_chunks (seq, chunk) FROM STDIN;\n")
        copy_body = rewrite_sql[copy_start:].split("\n", 1)[1].split("\n\\.\n", 1)[0]
        chunks = [line.split("\t", 1)[1] for line in copy_body.splitlines()]
        decoded = json.loads(base64.b64decode("".join(chunks)).decode("utf-8"))
        self.assertEqual(len(decoded), 1)
        self.assertEqual(decoded[0]["schema"], "env_main")
        self.assertEqual(decoded[0]["id"], "a1b2c3d4e5f60718293a4b5c6d7e8f90")
        self.assertEqual(decoded[0]["oldLocation"], f"{special_prefix}/release-artifacts/{h_main}/a1b2c3d4e5f60718293a4b5c6d7e8f90")
        self.assertEqual(decoded[0]["newLocation"], f"/host-software/release-artifacts/{h_main}/a1b2c3d4e5f60718293a4b5c6d7e8f90")

    def test_release_artifacts_security_rejections_zero_pollution(self) -> None:
        rel_data = b"release-artifact-data-payload"
        h_main = hashlib.sha256(b"main").hexdigest()
        h_other = hashlib.sha256(b"other").hexdigest()
        aid = "art00112233445566778899aabbccdd"
        row = make_release_row("main", aid, rel_data)
        ver_bytes = b"good-version-bytes"
        ver_row = make_version_row("prod-a", "1.0.0", 0, ver_bytes)

        # 1. Backup rejects symlink, corrupt SHA-256, missing file, and untracked/wrong-env file.
        outside = self.tmp / "secret.txt"
        outside.write_bytes(b"secret")
        src_sym = self.tmp / "rel-bk-sym"
        (src_sym / "release-artifacts" / h_main).mkdir(parents=True, mode=0o700)
        os.symlink(outside, src_sym / "release-artifacts" / h_main / aid)
        out_sym = self.tmp / "out-rel-sym.tar"
        with self.assertRaisesRegex(ValueError, "符号链接"):
            MOD["backup_software_content"](src_sym, out_sym, release_artifacts=[row])
        self.assertFalse(out_sym.exists())

        src_sym_inc = self.tmp / "rel-bk-sym-inc"
        (src_sym_inc / "release-artifacts" / h_main).mkdir(parents=True, mode=0o700)
        (src_sym_inc / "release-artifacts" / h_main / aid).write_bytes(rel_data)
        os.symlink(outside, src_sym_inc / "release-artifacts" / h_main / ".incoming-evil")
        with self.assertRaisesRegex(ValueError, "符号链接"):
            MOD["backup_software_content"](src_sym_inc, self.tmp / "out-sym-inc.tar", release_artifacts=[row])

        src_mixed = self.tmp / "rel-bk-mixed"
        (src_mixed / "release-artifacts" / h_other).mkdir(parents=True, mode=0o700)
        (src_mixed / "release-artifacts" / h_other / aid).write_bytes(rel_data)
        with self.assertRaisesRegex(ValueError, "未登记|归属不符"):
            MOD["backup_software_content"](src_mixed, self.tmp / "out-mixed.tar", release_artifacts=[row])

        # 2. Restore rejects tampered SHA-256 while leaving BOTH versions/ and release-artifacts/ unpolluted!
        bad_rel_tar = self.tmp / "bad-rel-with-good-ver.tar"
        with tarfile.open(bad_rel_tar, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, "versions/prod-a/1.0.0/artifact-0", ver_bytes)
            add_file(tar, f"release-artifacts/{h_main}/{aid}", b"RELEASE-artifact-data-payload")
        pkg_dir = self.tmp / "pkg-atomic-check"
        pkg_dir.mkdir(mode=0o700)
        with self.assertRaisesRegex(ValueError, "SHA-256"):
            MOD["db_verified_software_content"](bad_rel_tar, pkg_dir, version_artifacts=[ver_row], release_artifacts=[row])
        self.assertEqual(list(pkg_dir.iterdir()), [], "neither versions nor release-artifacts may be published on failure")

        # 3. Restore rejects missing release artifact, wrong-env file, symlink, traversal, duplicate, over-limit, and bad DB metadata.
        good_tar = self.tmp / "good-rel.tar"
        with tarfile.open(good_tar, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, f"release-artifacts/{h_main}/{aid}", rel_data)

        missing_tar = self.tmp / "missing-rel.tar"
        with tarfile.open(missing_tar, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, "release-artifacts")
        pkg2 = self.tmp / "pkg-missing-rel"
        pkg2.mkdir(mode=0o700)
        with self.assertRaisesRegex(ValueError, "缺少"):
            MOD["db_verified_software_content"](missing_tar, pkg2, release_artifacts=[row])
        self.assertEqual(list(pkg2.iterdir()), [])

        # Missing software.tar when DB has local release artifact.
        with self.assertRaisesRegex(ValueError, "software.tar"):
            MOD["db_verified_software_content"](None, pkg2, release_artifacts=[row])

        # Wrong-env placement in archive (mixed/cross-env).
        wrong_env_tar = self.tmp / "wrong-env-rel.tar"
        with tarfile.open(wrong_env_tar, "w") as tar:
            add_dir(tar, ".")
            add_file(tar, f"release-artifacts/{h_other}/{aid}", rel_data)
        with self.assertRaisesRegex(ValueError, "未登记|归属不符"):
            MOD["db_verified_software_content"](wrong_env_tar, pkg2, release_artifacts=[row])
        self.assertEqual(list(pkg2.iterdir()), [])

        # Over size limit.
        with self.assertRaisesRegex(ValueError, "限额"):
            MOD["db_verified_software_content"](good_tar, pkg2, release_artifacts=[row], max_release_bytes=len(rel_data) - 1)
        self.assertEqual(list(pkg2.iterdir()), [])

        # Symlink in release-artifacts/.incoming-* rejected at preflight before target creation.
        sym_rel_tar = self.tmp / "sym-rel.tar"
        with tarfile.open(sym_rel_tar, "w") as tar:
            add_dir(tar, ".")
            add_dir(tar, "release-artifacts")
            add_dir(tar, f"release-artifacts/{h_main}")
            add_symlink(tar, f"release-artifacts/{h_main}/.incoming-sym", "/etc/passwd")
        dst_sym = self.tmp / "dst-sym-rel"
        with self.assertRaisesRegex(ValueError, "符号链接"):
            MOD["environment_packages"](sym_rel_tar, dst_sym)
        self.assertFalse(os.path.lexists(dst_sym))

        # DB row ownership mismatch (storageEnvId != environmentId), hasBody=True, or storageLocation escape / non-canonical rejected.
        for bad_row in (
            make_release_row("main", aid, rel_data, storage_env_id="other"),
            make_release_row("main", aid, rel_data, has_body=True),
            make_release_row("main", aid, rel_data, storage_override=f"/host-software/release-artifacts/{h_other}/{aid}"),
            make_release_row("main", aid, rel_data, storage_override="/etc/passwd"),
            make_release_row("main", aid, rel_data, storage_override=f"/release-artifacts/{h_main}/{aid}"),
            make_release_row("main", aid, rel_data, storage_override=f"/host-software//release-artifacts/{h_main}/{aid}"),
            make_release_row("main", aid, rel_data, storage_override=f"/host-software/release-artifacts/{h_main}/{aid}/"),
        ):
            with self.assertRaises(ValueError):
                MOD["db_verified_software_content"](good_tar, pkg2, release_artifacts=[bad_row])
        self.assertEqual(list(pkg2.iterdir()), [])


if __name__ == "__main__":
    unittest.main()
