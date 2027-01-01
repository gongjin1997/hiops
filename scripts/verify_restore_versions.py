"""Recheck restored artifact bytes, version identities and authenticated APIs."""
from __future__ import annotations

import argparse
import hashlib
import http.cookiejar
import json
from itertools import groupby
import os
from pathlib import Path
import re
import subprocess
import urllib.error
import urllib.parse
import urllib.request

IDENT_RE = re.compile(r"^[A-Za-z0-9._-]+$")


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
        "'id', id, 'product', product, 'version', version, 'status', status, 'manifestSha256', manifest_sha256"
        ")::text FROM delivery_product_versions "
        f"WHERE product = '{product}' AND version = '{version}'"
    )
    raw_ver = read_sql(state_dir, ver_sql)
    if not raw_ver:
        raise AssertionError(f"missing delivery_product_versions record for {product} {version} in {state_dir}")
    ver = json.loads(raw_ver)
    if ver.get("status") != "ready":
        raise AssertionError(f"unexpected version row in {state_dir}: {ver}")
    ver_id = str(ver.get("id") or "")
    if not IDENT_RE.fullmatch(ver_id):
        raise AssertionError(f"unexpected version id in {state_dir}: {ver_id!r}")

    art_sql = (
        "SELECT coalesce(json_agg(json_build_object("
        "'id', artifact_id, 'relPath', rel_path, 'sha256', sha256, "
        "'size', size_bytes, 'fileId', file_id"
        ") ORDER BY artifact_id), '[]'::json)::text "
         "FROM delivery_version_artifacts a JOIN artifact_files f ON f.id=a.file_id "
        f"WHERE version_id = '{ver_id}'"
    )
    arts = json.loads(read_sql(state_dir, art_sql) or "[]")
    if not arts or any(not (a.get("fileId") or "").strip() for a in arts):
        raise AssertionError(f"missing version artifacts or file reference in {state_dir}: {arts}")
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


def check_file_rows(rows):
    """Reconstruct a file one block at a time without trusting per-block checks."""
    count = 0
    for file_id, parts in groupby(rows, key=lambda row: row[0]):
        digest = hashlib.sha256()
        size = 0
        for index, (_, expected, length, part, data) in enumerate(parts):
            if part != str(index) and not (part == "-" and length == "0"):
                raise AssertionError(f"missing block in {file_id}")
            block = bytes.fromhex(data)
            size += len(block)
            digest.update(block)
        if digest.hexdigest() != expected or size != int(length):
            raise AssertionError(f"restored file mismatch for {file_id}")
        count += 1
    return count


def verify_local_bytes(instance):
    stamp = instance_stamp(instance)
    db = "hiops-db-" + stamp
    _assert_container_owned(db, stamp)
    query = """SELECT f.id,f.sha256,f.size_bytes,coalesce(p.part_no::text,'-'),
        coalesce(encode(b.body,'hex'),'') FROM artifact_files f
        LEFT JOIN artifact_parts p ON p.file_id=f.id
        LEFT JOIN artifact_blocks b ON (b.scope,b.target,b.sha256)=(p.scope,p.target,p.sha256)
        WHERE f.published_at IS NOT NULL ORDER BY f.id,p.part_no"""
    cmd = ["docker", "exec", db, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "hiops",
           "-d", "hiops", "-Atqc", query]
    with subprocess.Popen(cmd, stdout=subprocess.PIPE, text=True) as proc:
        try:
            count = check_file_rows(row.rstrip("\n").split("|") for row in proc.stdout)
        except BaseException:
            proc.kill()
            raise
        if proc.wait() != 0 or count == 0:
            raise AssertionError(f"no verified files at {instance}")
    return count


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
                or got.get("size") != int(exp["size"])
                or "storageLocation" in got or "fileId" in got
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

    files = "SELECT id,sha256,size_bytes FROM artifact_files WHERE published_at IS NOT NULL ORDER BY id"
    expected = _read_sql_default(src, files)
    for dst in [restored, repeated]:
        if _read_sql_default(dst, files) != expected:
            raise AssertionError("restored manifest differs from source")
        print(f"PASS {dst.name} verified {verify_local_bytes(dst)} files by streaming SHA-256")

    if args.browser == 1:
        src_ver, src_arts = verify_product_version_records_db(
            _read_sql_default, src, [restored, repeated], args.product, args.version
        )
        admin_pw = os.environ.get("HIOPS_ADMIN_PASSWORD", "")
        if not admin_pw:
            raise AssertionError("HIOPS_ADMIN_PASSWORD is required for restored API verification")
        for origin in (args.restored_origin, args.repeated_origin):
            verify_restored_version_api(origin, admin_pw, src_ver, src_arts)
            print(f"PASS {origin} verified product version {args.product} {args.version}")

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
