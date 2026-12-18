"""Independent verification of restored environment packages and product versions.

Invoked by scripts/verify after restored and repeated-restored instances start.
Verifies:
  1. Environment software packages (<sha256(env)>/<sha512>.tar.gz) preserved with SHA-512 & inode isolation.
  2. Sample product version DB records (delivery_product_versions & delivery_version_artifacts) intact.
  3. Restored product version artifacts on host disk AND inside the running web container match SHA-256 & are readable.
  4. Restored web API serves the sample product version metadata and artifact manifest cleanly (then logs out).
  5. Pre-backup transient locks (.locks), staging (.staging), upload temps (.upload-*), and symlinks were NOT restored.
"""
from __future__ import annotations

import argparse
import hashlib
import http.cookiejar
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import urllib.error
import urllib.parse
import urllib.request

CONTAINER_SOFTWARE_PREFIX = "/host-software/"
ENV_HASH_RE = re.compile(r"^[0-9a-f]{64}$")
PKG_NAME_RE = re.compile(r"^[0-9a-f]{128}\.tar\.gz$")
IDENT_RE = re.compile(r"^[A-Za-z0-9._-]+$")


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def sha512_file(path: Path) -> str:
    h = hashlib.sha512()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def instance_stamp(state_dir: Path) -> str:
    return hashlib.sha256(str(state_dir).encode("utf-8")).hexdigest()[:12]


def _assert_container_owned(container: str, expected_stamp: str) -> None:
    label = subprocess.check_output(
        ["docker", "inspect", "-f", '{{index .Config.Labels "hiops.instance"}}', container],
        text=True,
    ).strip()
    if label != expected_stamp:
        raise AssertionError(
            f"container {container} does not belong to isolated instance {expected_stamp} (label={label!r})"
        )


def verify_env_software_packages(
    src_sw: Path,
    dst_sw: Path,
    distinct_from: list[Path] | None = None,
) -> int:
    items = sorted(
        p for p in src_sw.glob("*/*.tar.gz")
        if ENV_HASH_RE.fullmatch(p.parent.name) and PKG_NAME_RE.fullmatch(p.name)
    )
    if not items:
        raise AssertionError(f"no source environment software packages found under {src_sw}")
    peer_roots = [src_sw] + list(distinct_from or [])
    for src_pkg in items:
        rel = src_pkg.relative_to(src_sw)
        dst_pkg = dst_sw / rel
        if not dst_pkg.exists() or dst_pkg.is_symlink() or not dst_pkg.is_file():
            raise AssertionError(f"missing or invalid restored environment package: {dst_pkg}")
        for peer_root in peer_roots:
            peer_pkg = peer_root / rel
            if peer_pkg.exists() and dst_pkg.samefile(peer_pkg):
                raise AssertionError(f"restored package shares inode with {peer_pkg}: {dst_pkg}")
        if dst_pkg.stat().st_size != src_pkg.stat().st_size:
            raise AssertionError(f"size mismatch for {rel}: {dst_pkg.stat().st_size} != {src_pkg.stat().st_size}")
        got_sha512 = sha512_file(dst_pkg)
        if got_sha512 + ".tar.gz" != src_pkg.name:
            raise AssertionError(f"SHA-512 mismatch for {rel}: {got_sha512}")
    return len(items)


def verify_no_locks_or_staging(dst_sw: Path) -> None:
    if dst_sw.is_symlink() or not dst_sw.is_dir():
        raise AssertionError(f"restored software-packages directory missing or invalid: {dst_sw}")
    for root, dirs, files in os.walk(dst_sw, followlinks=False):
        root_path = Path(root)
        for name in dirs + files:
            p = root_path / name
            if p.is_symlink():
                raise AssertionError(f"unexpected symlink in restored software-packages: {p}")
            if name in (".locks", ".staging") or name.startswith(".upload-"):
                raise AssertionError(f"transient lock/staging/upload entry was restored: {p}")


def verify_source_transient_fixtures_present(
    src_sw: Path,
    browser: int,
    product: str,
    version: str,
) -> None:
    main_scope = src_sw / hashlib.sha256(b"main").hexdigest()
    upload_tmp = main_scope / ".upload-verify-transient.tmp"
    if not upload_tmp.is_file() or upload_tmp.is_symlink():
        raise AssertionError(f"expected pre-backup upload temp fixture to exist on source: {upload_tmp}")
    if browser == 1:
        lock_file = src_sw / "versions" / ".locks" / f"{product}@{version}"
        staging_dir = src_sw / "versions" / ".staging"
        if not lock_file.is_file() or lock_file.is_symlink():
            raise AssertionError(f"expected pre-backup lock file to exist on source: {lock_file}")
        if not staging_dir.is_dir() or not any(p.is_file() for p in staging_dir.rglob("*")):
            raise AssertionError(f"expected pre-backup transient staging file under source: {staging_dir}")


def host_path_for_storage_location(sw_root: Path, storage_location: str) -> Path:
    if not storage_location.startswith(CONTAINER_SOFTWARE_PREFIX):
        raise AssertionError(f"unexpected artifact storage_location outside {CONTAINER_SOFTWARE_PREFIX}: {storage_location}")
    rel = PurePosixPath(storage_location[len(CONTAINER_SOFTWARE_PREFIX):])
    if rel.is_absolute() or ".." in rel.parts or not rel.parts or rel.parts[0] != "versions":
        raise AssertionError(f"unsafe artifact storage_location: {storage_location}")
    if any(part in (".locks", ".staging") or part.startswith(".upload-") for part in rel.parts):
        raise AssertionError(f"artifact storage_location points into transient directory: {storage_location}")
    return sw_root.joinpath(*rel.parts)


def verify_product_version_artifacts_on_disk(
    src_sw: Path,
    dst_sw: Path,
    expected_artifacts: list[dict],
    distinct_from: list[Path] | None = None,
) -> int:
    if not expected_artifacts:
        raise AssertionError("expected at least one transferred product version artifact")
    peer_roots = [src_sw] + list(distinct_from or [])
    for art in expected_artifacts:
        loc = art["storageLocation"]
        src_file = host_path_for_storage_location(src_sw, loc)
        dst_file = host_path_for_storage_location(dst_sw, loc)
        if not src_file.is_file() or src_file.is_symlink():
            raise AssertionError(f"source version artifact missing or invalid: {src_file}")
        if not dst_file.exists() or dst_file.is_symlink() or not dst_file.is_file():
            raise AssertionError(f"restored version artifact missing or invalid: {dst_file}")
        if not os.access(dst_file, os.R_OK):
            raise AssertionError(f"restored version artifact not readable: {dst_file}")
        for peer_root in peer_roots:
            peer_file = host_path_for_storage_location(peer_root, loc)
            if peer_file.exists() and dst_file.samefile(peer_file):
                raise AssertionError(f"restored version artifact shares inode with {peer_file}: {dst_file}")
        src_size = src_file.stat().st_size
        dst_size = dst_file.stat().st_size
        if dst_size != src_size or dst_size != int(art["size"]):
            raise AssertionError(f"artifact size mismatch for {loc}: dst={dst_size} src={src_size} db={art['size']}")
        got_sha = sha256_file(dst_file)
        want_sha = art["sha256"]
        if got_sha != want_sha or sha256_file(src_file) != want_sha:
            raise AssertionError(f"artifact SHA-256 mismatch for {loc}: got={got_sha} want={want_sha}")
    return len(expected_artifacts)


def _read_sql_default(state_dir: Path, sql: str) -> str:
    stamp = instance_stamp(state_dir)
    db_container = "hiops-db-" + stamp
    _assert_container_owned(db_container, stamp)
    return subprocess.check_output(
        ["docker", "exec", db_container, "psql", "-X", "-U", "hiops", "-d", "hiops", "-Atqc", sql],
        text=True,
    ).strip()


def load_version_records(read_sql, state_dir: Path, product: str, version: str) -> tuple[dict, list[dict]]:
    if not IDENT_RE.fullmatch(product) or not IDENT_RE.fullmatch(version):
        raise AssertionError(f"invalid sample product/version identifier: {product!r} {version!r}")
    ver_sql = (
        "SELECT json_build_object("
        "'id', id, 'product', product, 'version', version, 'formatVersion', format_version, "
        "'scope', scope, 'status', status, 'manifestSha256', manifest_sha256"
        ")::text FROM delivery_product_versions "
        f"WHERE product = '{product}' AND version = '{version}' AND scope = 'platform'"
    )
    raw_ver = read_sql(state_dir, ver_sql)
    if not raw_ver:
        raise AssertionError(f"missing delivery_product_versions record for {product} {version} in {state_dir}")
    ver = json.loads(raw_ver)
    if ver.get("status") != "ready" or ver.get("formatVersion") != 2 or ver.get("scope") != "platform":
        raise AssertionError(f"unexpected version row in {state_dir}: {ver}")
    ver_id = str(ver.get("id") or "")
    if not IDENT_RE.fullmatch(ver_id):
        raise AssertionError(f"unexpected version id in {state_dir}: {ver_id!r}")

    art_sql = (
        "SELECT coalesce(json_agg(json_build_object("
        "'id', artifact_id, 'relPath', rel_path, 'sha256', sha256, "
        "'size', size_bytes, 'storageLocation', storage_location, 'transferred', transferred"
        ") ORDER BY artifact_id), '[]'::json)::text "
        "FROM delivery_version_artifacts "
        f"WHERE version_id = '{ver_id}'"
    )
    arts = json.loads(read_sql(state_dir, art_sql) or "[]")
    if not arts or any(not a.get("transferred") for a in arts):
        raise AssertionError(f"missing or untransferred version artifacts in {state_dir}: {arts}")
    return ver, arts


def verify_product_version_records_db(
    read_sql,
    src_dir: Path,
    dst_dirs: list[Path],
    product: str,
    version: str,
) -> tuple[dict, list[dict]]:
    src_ver, src_arts = load_version_records(read_sql, src_dir, product, version)
    for dst_dir in dst_dirs:
        dst_ver, dst_arts = load_version_records(read_sql, dst_dir, product, version)
        if dst_ver != src_ver:
            raise AssertionError(f"restored version record mismatch in {dst_dir}: {dst_ver} != {src_ver}")
        if dst_arts != src_arts:
            raise AssertionError(f"restored version artifacts mismatch in {dst_dir}: {dst_arts} != {src_arts}")
    return src_ver, src_arts


def verify_container_artifact_readability(state_dir: Path, expected_artifacts: list[dict]) -> None:
    stamp = instance_stamp(state_dir)
    web_container = "hiops-web-" + stamp
    _assert_container_owned(web_container, stamp)
    for art in expected_artifacts:
        loc = art["storageLocation"]
        host_path_for_storage_location(state_dir / "software-packages", loc)
        out = subprocess.check_output(
            [
                "docker",
                "exec",
                web_container,
                "sh",
                "-ec",
                'test -f "$1" && test ! -L "$1" && test -r "$1" && sha256sum "$1"',
                "_",
                loc,
            ],
            text=True,
        ).strip()
        got_sha = out.split()[0] if out else ""
        if got_sha != art["sha256"]:
            raise AssertionError(f"container {web_container} artifact SHA-256 mismatch at {loc}: {got_sha} != {art['sha256']}")


def verify_restored_version_api(
    origin: str,
    admin_password: str,
    expected_version: dict,
    expected_artifacts: list[dict],
) -> None:
    url = urllib.parse.urlsplit(origin)
    if url.scheme != "http" or url.hostname != "127.0.0.1" or not url.port or url.path != "":
        raise AssertionError(f"restored API verification requires private loopback origin, got: {origin!r}")
    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(jar))

    def call(method: str, path: str, body: dict | None = None) -> tuple[int, dict]:
        data = json.dumps(body).encode("utf-8") if body is not None else None
        headers = {}
        if data is not None:
            headers["Content-Type"] = "application/json"
        if method not in ("GET", "HEAD", "OPTIONS"):
            for c in jar:
                if c.name == "hiops_csrf":
                    headers["X-CSRF-Token"] = c.value
        req = urllib.request.Request(origin + path, data=data, headers=headers, method=method)
        try:
            with opener.open(req, timeout=10) as resp:
                raw = resp.read().decode("utf-8")
                return resp.status, (json.loads(raw) if raw.strip() else {})
        except urllib.error.HTTPError as e:
            raw = e.read().decode("utf-8", errors="replace")
            return e.code, (json.loads(raw) if raw.strip().startswith("{") else {"raw": raw})

    st_login, _ = call("POST", "/api/v1/login", {"username": "admin", "password": admin_password})
    if st_login != 200:
        raise AssertionError(f"restored instance login failed at {origin}: HTTP {st_login}")
    st_out = 0
    st_me = 0
    try:
        q = urllib.parse.urlencode({"product": expected_version["product"]})
        for list_path in (
            f"/api/v1/system/product-versions?{q}",
            f"/api/v1/environments/main/product-versions?{q}",
        ):
            st_list, listed = call("GET", list_path)
            if st_list != 200:
                raise AssertionError(f"GET {list_path} failed at {origin}: HTTP {st_list}")
            items = listed.get("items") or []
            match = next(
                (v for v in items if v.get("id") == expected_version["id"] and v.get("version") == expected_version["version"]),
                None,
            )
            if not match or match.get("manifestSha256") != expected_version["manifestSha256"]:
                raise AssertionError(f"restored version list {list_path} missing expected record at {origin}: {items}")

        st_det, detail = call("GET", f"/api/v1/system/product-versions/{urllib.parse.quote(expected_version['id'], safe='')}")
        if st_det != 200:
            raise AssertionError(f"GET /api/v1/system/product-versions/{{id}} failed at {origin}: HTTP {st_det}")
        if detail.get("manifestSha256") != expected_version["manifestSha256"]:
            raise AssertionError(f"restored version detail manifestSha256 mismatch at {origin}: {detail}")
        by_id = {a.get("id"): a for a in (detail.get("artifacts") or [])}
        for exp in expected_artifacts:
            got = by_id.get(exp["id"])
            if not got:
                raise AssertionError(f"restored version detail missing artifact {exp['id']} at {origin}")
            if (
                got.get("path") != exp["relPath"]
                or got.get("checksum_sha256") != exp["sha256"]
                or int(got.get("size") or 0) != int(exp["size"])
                or got.get("storageLocation") != exp["storageLocation"]
                or not got.get("transferred")
            ):
                raise AssertionError(f"restored version artifact metadata mismatch at {origin}: got={got} want={exp}")
    finally:
        st_out, _ = call("POST", "/api/v1/logout")
        st_me, _ = call("GET", "/api/v1/me")
    if st_out != 200:
        raise AssertionError(f"restored instance logout failed at {origin}: HTTP {st_out}")
    if st_me != 401:
        raise AssertionError(f"restored instance session remained active after logout at {origin}: HTTP {st_me}")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Verify restored environment packages and product versions")
    parser.add_argument("--verify-dir", required=True)
    parser.add_argument("--browser", type=int, choices=(0, 1), required=True)
    parser.add_argument("--product", default="sample-erp")
    parser.add_argument("--version", default="2.4.6.8")
    parser.add_argument("--restored-origin", required=True)
    parser.add_argument("--repeated-origin", required=True)
    args = parser.parse_args(argv)

    base = Path(args.verify_dir)
    src = base / "source"
    restored = base / "restored"
    repeated = base / "restored-twice"

    src_sw = src / "software-packages"
    restored_sw = restored / "software-packages"
    repeated_sw = repeated / "software-packages"

    verify_source_transient_fixtures_present(src_sw, args.browser, args.product, args.version)
    for target_name, dst_sw, peers in (
        ("restored", restored_sw, []),
        ("restored-twice", repeated_sw, [restored_sw]),
    ):
        pkg_count = verify_env_software_packages(src_sw, dst_sw, distinct_from=peers)
        verify_no_locks_or_staging(dst_sw)
        print(f"PASS {target_name}: verified {pkg_count} environment software package(s) and zero locks/staging")

    if args.browser == 1:
        src_ver, src_arts = verify_product_version_records_db(
            _read_sql_default, src, [restored, repeated], args.product, args.version
        )
        admin_pw = os.environ.get("HIOPS_ADMIN_PASSWORD", "")
        if not admin_pw:
            raise AssertionError("HIOPS_ADMIN_PASSWORD is required for restored API verification")
        for target_name, dst, dst_sw, peers, origin in (
            ("restored", restored, restored_sw, [], args.restored_origin),
            ("restored-twice", repeated, repeated_sw, [restored_sw], args.repeated_origin),
        ):
            art_count = verify_product_version_artifacts_on_disk(src_sw, dst_sw, src_arts, distinct_from=peers)
            verify_container_artifact_readability(dst, src_arts)
            verify_restored_version_api(origin, admin_pw, src_ver, src_arts)
            print(
                f"PASS {target_name}: verified sample product version {args.product} {args.version} "
                f"({art_count} artifact(s) host+container SHA-256, DB & API readability, zero locks/staging)"
            )

    print("PASS restored independent environment software package repository and digest identity")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
