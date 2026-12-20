#!/usr/bin/env python3
"""Run the P6-09 real Salt 3008.6 + isolated PostgreSQL 16 HTTP E2E Go test.

Inputs are the official pinned Salt 3008.6 Linux x86-64 onedir archive, local
Python and PostgreSQL 16 images (never pulled), and the compiled Go test binary
built with -tags=saltintegration.
"""

import argparse
from contextlib import ExitStack
from hashlib import sha256
import json
import os
from pathlib import Path
import platform
import secrets
import shutil
import signal
import ssl
import subprocess
import sys
import tempfile
import time
import urllib.request


DOCKER = ("docker", "--host", "unix:///var/run/docker.sock")
ARCHIVE_SHA256 = "358fafbd598eee4854848068bd56dc718a1a955f8d6f56b983831bcaa3b82eda"

MINION_OK = "p609-salt-minion-01"
MINION_DOWN = "p609-salt-minion-down"
MINION_REJECTED = "p609-salt-minion-rej"
MINION_UNREG = "p609-salt-minion-unreg"

FILE_SOURCE = "salt://file/p609/app.txt"
FILE_DEST = "/opt/hiops/files/p609/app.txt"
FILE_BODY = b"[service]\nname=p609-real-salt-managed\nport=18080\nmode=strict\n"

SCRIPT_SOURCE = "salt://script/p609/check.sh"
SCRIPT_BODY = b'#!/bin/sh\necho "P609_SCRIPT:$1:$APP_ENV"\n'

BOOT = r'''
set -eu
umask 022
mkdir -p /opt/salt-proof /run/salt-proof/master /run/salt-proof/minion /run/salt-proof/keys
python3 -c 'import lzma,shutil,sys; shutil.copyfileobj(lzma.open("/vendor/salt.tar.xz","rb"),sys.stdout.buffer)' | tar -xf - -C /opt/salt-proof
export PATH="/opt/salt-proof/salt:$PATH"
for tool in salt-master salt-minion salt-api salt-key; do "$tool" --version; done > /run/salt-proof/versions.txt
mkdir -p /fixture/fileserver/file/p609 /fixture/fileserver/script/p609 /opt/hiops/files/p609
cp /fixture/app.txt /fixture/fileserver/file/p609/app.txt
chmod 0644 /fixture/fileserver/file/p609/app.txt
cp /fixture/check.sh /fixture/fileserver/script/p609/check.sh
chmod 0644 /fixture/fileserver/script/p609/check.sh
cp /fixture/master /run/salt-proof/master/master
cp /fixture/minion /run/salt-proof/minion/minion
salt-master -c /run/salt-proof/master -l warning > /run/salt-proof/master.log 2>&1 &
master=$!
salt-minion -c /run/salt-proof/minion -l warning > /run/salt-proof/minion.log 2>&1 &
minion=$!
stop() {
 status=$?
 kill "$master" "$minion" "${api:-}" 2>/dev/null || true
 if test "$status" -ne 0; then
  for log in /run/salt-proof/master.log /run/salt-proof/minion.log /run/salt-proof/key.log /run/salt-proof/api.log /run/salt-proof/master/log /run/salt-proof/minion/log; do
   if test -s "$log"; then tail -n 15 "$log"; fi
  done
 fi
}
trap stop EXIT
trap 'exit 0' INT TERM
for attempt in $(seq 1 120); do
 if test -s /run/salt-proof/master/pki/minions_pre/p609-salt-minion-01; then break; fi
 kill -0 "$master" "$minion"
 sleep .25
done
python3 -c 'from pathlib import Path; base=Path("/run/salt-proof"); a,b=(base.joinpath(p).read_bytes().strip() for p in ("master/pki/minions_pre/p609-salt-minion-01","minion/pki/minion.pub")); assert a==b and a.startswith(b"-----BEGIN PUBLIC KEY-----")'
salt-key -c /run/salt-proof/master -a p609-salt-minion-01 -y > /run/salt-proof/key.log 2>&1
mkdir -p /run/salt-proof/master/pki/minions /run/salt-proof/master/pki/minions_rejected
cp /fixture/down.pub /run/salt-proof/master/pki/minions/p609-salt-minion-down
cp /fixture/rejected.pub /run/salt-proof/master/pki/minions_rejected/p609-salt-minion-rej
salt-api -c /run/salt-proof/master -l warning > /run/salt-proof/api.log 2>&1 &
api=$!
wait "$api"
'''


def checked(args, *, timeout=30, data=None):
    result = subprocess.run(args, input=data, capture_output=True, timeout=timeout)
    if result.returncode != 0:
        operation = args[3] if args[:3] == [*DOCKER] else args[0]
        detail = (result.stderr or result.stdout).decode(errors="replace").strip()
        raise RuntimeError(f"{operation} failed with exit status {result.returncode}: {detail[:300]}")
    return result.stdout


def digest(filename):
    value = sha256()
    with filename.open("rb") as stream:
        for block in iter(lambda: stream.read(1 << 20), b""):
            value.update(block)
    return value.hexdigest()


def generate_public_key(folder, stem):
    key_path = folder / f"{stem}.key"
    pub_path = folder / f"{stem}.pub"
    checked(["openssl", "genrsa", "-out", str(key_path), "2048"])
    checked(["openssl", "rsa", "-in", str(key_path), "-pubout", "-out", str(pub_path)])
    key_path.unlink(missing_ok=True)


def prepare_pam_account(folder, password, image):
    fields = {}
    for filename in ("passwd", "shadow"):
        args = [*DOCKER, "run", "--rm", "--pull=never", "--read-only", "--network=none", "--entrypoint", "cat", image, "/etc/" + filename]
        fields[filename] = checked(args).decode().rstrip("\n")
        if any(line.startswith("saltproof:") for line in fields[filename].splitlines()):
            raise RuntimeError("local Python image already contains saltproof PAM identity")
    encoded = checked(["openssl", "passwd", "-6", "-stdin"], data=(password + "\n").encode()).decode().strip()
    if not encoded.startswith("$6$"):
        raise RuntimeError("could not prepare temporary PAM credential")
    (folder / "passwd").write_text(fields["passwd"] + "\nsaltproof:x:23456:65534::/nonexistent:/usr/sbin/nologin\n")
    days = int(time.time()) // 86400
    (folder / "shadow").write_text(fields["shadow"] + f"\nsaltproof:{encoded}:{days}:0:99999:7:::\n")


def readonly_mounts(folder):
    paths = (
        "/opt/hiops/files:rw,nosuid,nodev,mode=0755,size=32m",
        "/fixture/fileserver:rw,nosuid,nodev,mode=0700,size=16m",
        "/run:rw,nosuid,nodev,mode=0755,size=64m",
        "/tmp:rw,exec,nosuid,nodev,mode=1777,size=32m",
        "/opt/salt-proof:rw,exec,nosuid,nodev,mode=0755,size=384m",
        "/root/.local:rw,nosuid,nodev,mode=0700,size=16m",
        "/var/cache/salt:rw,nosuid,nodev,mode=0755,size=64m",
        "/var/log/salt:rw,nosuid,nodev,mode=0755,size=16m",
    )
    options = ["--read-only"]
    for path in paths:
        options.extend(("--tmpfs", path))
    for name in ("passwd", "shadow"):
        options.extend(("--volume", f"{folder / name}:/etc/{name}:ro"))
    return options


def prepare_salt_fixture(folder, password, image):
    (folder / "fileserver").mkdir()
    (folder / "app.txt").write_bytes(FILE_BODY)
    (folder / "check.sh").write_bytes(SCRIPT_BODY)
    (folder / "boot").write_text(BOOT)
    prepare_pam_account(folder, password, image)
    generate_public_key(folder, "down")
    generate_public_key(folder, "rejected")
    (folder / "master").write_text(rf"""interface: 127.0.0.1
pki_dir: /run/salt-proof/master/pki
cachedir: /run/salt-proof/master/cache
sock_dir: /run/salt-proof/master/sock
pidfile: /run/salt-proof/master/pid
log_file: /run/salt-proof/master/log
open_mode: false
auto_accept: false
file_recv: true
file_recv_max_size: 16
timeout: 1
gather_job_timeout: 1
netapi_enable_clients:
  - local
  - local_async
  - runner
  - wheel
rest_cherrypy:
  host: 0.0.0.0
  port: 8443
  ssl_crt: /fixture/server.crt
  ssl_key: /fixture/server.key
  webhook_disable_auth: false
file_roots:
  base:
    - /fixture/fileserver
fileserver_followsymlinks: false
hash_type: sha256
external_auth:
  pam:
    saltproof:
      - '{MINION_OK}':
        - '^test\.ping$'
        - '^cp\.hash_file$'
        - '^cp\.get_file$'
        - '^cp\.push$'
        - '^file\.stats$'
        - '^file\.readdir$'
        - '^file\.is_hardlink$'
        - '^file\.copy$'
        - '^file\.chown$'
        - '^file\.set_mode$'
        - '^file\.check_hash$'
        - '^cmd\.run_all$'
        - '^cmd\.script$'
        - '^hashutil\.base64_encodefile$'
        - '^grains\.item$'
        - '^status\.diskusage$'
      - '{MINION_DOWN}':
        - '^test\.ping$'
      - '{MINION_REJECTED}':
        - '^test\.ping$'
      - '{MINION_UNREG}':
        - '^test\.ping$'
      - '@wheel':
        - '^key\.list_all$'
      - '@runner':
        - '^jobs\.lookup_jid$'
""")
    (folder / "minion").write_text(f"""id: {MINION_OK}
master: 127.0.0.1
pki_dir: /run/salt-proof/minion/pki
cachedir: /run/salt-proof/minion/cache
sock_dir: /run/salt-proof/minion/sock
pidfile: /run/salt-proof/minion/pid
log_file: /run/salt-proof/minion/log
master_tries: -1
random_reauth_delay: 1
retry_dns: 1
""")
    checked([
        "openssl", "req", "-new", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
        "-subj", "/CN=P6-09 isolated Salt 3008.6 fixture",
        "-addext", "subjectAltName=IP:127.0.0.1",
        "-keyout", str(folder / "server.key"),
        "-out", str(folder / "server.crt"),
    ])


def wait_salt_ready(base_url, cafile, username, password, container):
    ctx = ssl.create_default_context(cafile=str(cafile))

    def post(path, body, token=""):
        headers = {"Content-Type": "application/json", "Accept": "application/json"}
        if token:
            headers["X-Auth-Token"] = token
        req = urllib.request.Request(base_url + path, data=json.dumps(body).encode(), headers=headers)
        with urllib.request.urlopen(req, context=ctx, timeout=5) as reply:
            assert reply.status == 200
            return json.load(reply)

    end = time.monotonic() + 75
    while time.monotonic() < end:
        try:
            login = post("/login", {"username": username, "password": password, "eauth": "pam"})
            token = login["return"][0]["token"]
            reply = post("/", [
                {"client": "local", "fun": "test.ping", "tgt_type": "list", "tgt": [MINION_OK]},
                {"client": "wheel", "fun": "key.list_all", "match": "*"},
            ], token)
            ret = reply.get("return") or []
            if len(ret) >= 2 and ret[0] == {MINION_OK: True}:
                keys = ret[1].get("data", {}).get("return", {})
                minions = set(keys.get("minions") or [])
                rejected = set(keys.get("minions_rejected") or [])
                if {MINION_OK, MINION_DOWN}.issubset(minions) and MINION_REJECTED in rejected and MINION_UNREG not in minions:
                    probe = {}
                    for m in (MINION_OK, MINION_DOWN, MINION_REJECTED, MINION_UNREG):
                        t0 = time.monotonic()
                        r = post("/", [
                            {"client": "local", "fun": "test.ping", "tgt_type": "list", "tgt": [m]},
                            {"client": "wheel", "fun": "key.list_all", "match": m},
                        ], token)
                        dt_ms = int((time.monotonic() - t0) * 1000)
                        probe[m] = {"elapsedMs": dt_ms, "pingReturn": (r.get("return") or [None])[0]}
                    return probe
        except Exception:
            pass
        state = checked([*DOCKER, "inspect", "-f", "{{.State.Running}}", container]).strip()
        if state != b"true":
            logs = subprocess.run([*DOCKER, "logs", "--tail", "24", container], capture_output=True, timeout=10)
            emitted = (logs.stdout + logs.stderr).replace(password.encode(), b"[redacted]").decode(errors="replace").strip()
            raise RuntimeError("Salt container stopped before becoming ready\n" + emitted)
        time.sleep(0.4)
    raise RuntimeError("Salt 3008.6 HTTPS, wheel key.list_all, and Minion did not become ready")


def start_temp_postgres(cleanup, pg_image, secrets_to_redact):
    installed = subprocess.run([*DOCKER, "image", "inspect", pg_image], capture_output=True, timeout=20)
    if installed.returncode != 0:
        raise RuntimeError(f"local PostgreSQL image {pg_image} is required (never pulls)")
    pg_container = "hiops-p609-pg16-" + secrets.token_hex(6)
    pg_password = secrets.token_hex(12)
    secrets_to_redact.append(pg_password.encode())

    def stop_pg():
        subprocess.run([*DOCKER, "stop", "--time", "2", pg_container], capture_output=True, timeout=30)
        subprocess.run([*DOCKER, "rm", "-fv", pg_container], capture_output=True, timeout=20)

    cleanup.callback(stop_pg)
    checked([
        *DOCKER, "run", "--detach", "--pull=never", "--name", pg_container,
        "-p", "127.0.0.1::5432",
        "-e", "POSTGRES_USER=hiops",
        "-e", f"POSTGRES_PASSWORD={pg_password}",
        "-e", "POSTGRES_DB=hiops_p609",
        pg_image,
    ])
    port_raw = checked([*DOCKER, "port", pg_container, "5432/tcp"]).decode().strip().splitlines()[0]
    pg_port = port_raw.rsplit(":", 1)[1].strip()
    end = time.monotonic() + 35
    while time.monotonic() < end:
        # The init-only server accepts Unix sockets before the published TCP port is ready.
        ready = subprocess.run(
            [*DOCKER, "exec", pg_container, "pg_isready", "-h", "127.0.0.1", "-U", "hiops", "-d", "hiops_p609"],
            capture_output=True, timeout=10,
        )
        if ready.returncode == 0:
            break
        time.sleep(0.3)
    else:
        raise RuntimeError("temporary isolated PostgreSQL 16 did not become ready")
    dsn = f"postgres://hiops:{pg_password}@127.0.0.1:{pg_port}/hiops_p609?sslmode=disable"
    return dsn


def run(args):
    if (platform.system(), platform.machine()) != ("Linux", "x86_64"):
        raise RuntimeError("Salt 3008.6 onedir integration requires Linux x86-64")
    archive = args.archive.resolve(strict=True)
    binary = args.test_binary.resolve(strict=True)
    if digest(archive) != ARCHIVE_SHA256:
        raise RuntimeError("archive SHA-256 does not match the pinned Salt 3008.6 Linux x86-64 onedir artifact")
    installed = subprocess.run([*DOCKER, "image", "inspect", args.image], capture_output=True, timeout=20)
    if installed.returncode != 0:
        raise RuntimeError("Docker and the selected local Python image are required (never pulls)")

    salt_container = "hiops-p609-salt-" + secrets.token_hex(6)
    password = secrets.token_hex(12)
    secrets_to_redact = [password.encode()]

    def stop_salt():
        subprocess.run([*DOCKER, "stop", "--time", "2", salt_container], capture_output=True, timeout=30)
        subprocess.run([*DOCKER, "rm", "-f", salt_container], capture_output=True, timeout=20)

    with ExitStack() as cleanup:
        work = Path(cleanup.enter_context(tempfile.TemporaryDirectory(prefix="hiops-p609-salt-")))
        fixture, vendor = work / "fixture", work / "vendor"
        fixture.mkdir()
        vendor.mkdir()
        shutil.copyfile(archive, vendor / "salt.tar.xz")
        if digest(vendor / "salt.tar.xz") != ARCHIVE_SHA256:
            raise RuntimeError("archive changed while preparing fixture")
        prepare_salt_fixture(fixture, password, args.image)
        cleanup.callback(stop_salt)
        checked([
            *DOCKER, "run", "--detach", "--pull=never", "--name", salt_container,
            "--dns", "127.0.0.1",
            "-p", "127.0.0.1::8443",
            *readonly_mounts(fixture),
            "--volume", f"{fixture}:/fixture:ro",
            "--volume", f"{vendor}:/vendor:ro",
            args.image, "sh", "/fixture/boot",
        ])
        ro = checked([*DOCKER, "inspect", "-f", "{{.HostConfig.ReadonlyRootfs}}", salt_container]).strip()
        if ro != b"true":
            raise RuntimeError("Salt fixture requires a read-only container root")
        port_raw = checked([*DOCKER, "port", salt_container, "8443/tcp"]).decode().strip().splitlines()[0]
        if not port_raw.startswith("127.0.0.1:"):
            raise RuntimeError(f"Salt API must bind loopback only, got {port_raw}")
        salt_port = port_raw.rsplit(":", 1)[1].strip()
        base_url = f"https://127.0.0.1:{salt_port}"
        wire_probes = wait_salt_ready(base_url, fixture / "server.crt", "saltproof", password, salt_container)
        print("salt 3008.6 direct wire probes: " + json.dumps(wire_probes, sort_keys=True), flush=True)

        versions = checked([*DOCKER, "exec", salt_container, "cat", "/run/salt-proof/versions.txt"]).decode().splitlines()
        tools = ("salt-master", "salt-minion", "salt-api", "salt-key")
        if len(versions) != len(tools) or any(not line.startswith(tool + " 3008.6 ") for tool, line in zip(tools, versions)):
            raise RuntimeError("fixture did not run the four pinned Salt 3008.6 programs")

        env = os.environ.copy()
        dsn = start_temp_postgres(cleanup, args.pg_image, secrets_to_redact)
        for key in ("HIOPS_TEST_DATABASE_URL", "HIOPS_TEST_CATALOG_DSN", "HIOPS_TEST_RELEASE_DSN"):
            env[key] = dsn

        cfg_path = work / "private.json"
        cfg_path.write_text(json.dumps({
            "baseURL": base_url,
            "username": "saltproof",
            "password": password,
            "container": salt_container,
            "minionOk": MINION_OK,
            "minionDown": MINION_DOWN,
            "minionRejected": MINION_REJECTED,
            "minionUnreg": MINION_UNREG,
            "fileSource": FILE_SOURCE,
            "fileDest": FILE_DEST,
            "fileDigest": sha256(FILE_BODY).hexdigest(),
            "saltVersions": versions,
            "archiveSha256": ARCHIVE_SHA256,
            "wireProbes": wire_probes,
        }))
        env["HIOPS_TEST_SALT_P609_CONFIG"] = str(cfg_path)
        env["SSL_CERT_FILE"] = str(fixture / "server.crt")

        print(f"offline archive sha256={ARCHIVE_SHA256}; salt-api={base_url}", flush=True)
        print("isolated programs: " + ", ".join(versions), flush=True)
        print("root filesystem read-only; loopback-only bind; private tmpfs mounts", flush=True)

        test = subprocess.run(
            [str(binary), "-test.run=^TestP609RealSalt30086EndToEndPostgres$", "-test.v"],
            env=env, capture_output=True, timeout=240,
        )
        output = test.stdout + test.stderr
        for secret in secrets_to_redact:
            output = output.replace(secret, b"[redacted]")
        sys.stdout.buffer.write(output)
        sys.stdout.buffer.flush()
        if test.returncode != 0 or b"--- PASS: TestP609RealSalt30086EndToEndPostgres" not in output:
            raise RuntimeError("P6-09 real Salt 3008.6 + PG16 Go test did not pass")


if __name__ == "__main__":
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--test-binary", type=Path, required=True)
    parser.add_argument("--image", default="python:3.11-slim-bookworm")
    parser.add_argument("--pg-image", default="postgres:16.16")
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, lambda *_: sys.exit("interrupted"))
    signal.signal(signal.SIGINT, lambda *_: sys.exit("interrupted"))
    try:
        run(args)
    except (OSError, RuntimeError, subprocess.TimeoutExpired) as error:
        sys.exit(str(error))
