#!/usr/bin/env python3
"""Run the tagged Go Salt 3008.6 ops/script/push/scan integration test in an offline container."""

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
import subprocess
import sys
import tempfile
import time

DOCKER = ("docker", "--host", "unix:///var/run/docker.sock")
ARCHIVE_SHA256 = "358fafbd598eee4854848068bd56dc718a1a955f8d6f56b983831bcaa3b82eda"
MINION = "liveops-salt-proof-minion"
SCRIPT_BODY = b'#!/bin/sh\necho "SALT_SCRIPT:$1:$HIOPS_PARAM"\n'
COLLECT_BODY = b"salt-push-payload\x00\x01\x02\n"

BOOT = r'''
set -eu
umask 022
mkdir -p /opt/salt-proof /run/salt-proof/master /run/salt-proof/minion
python3 -c 'import lzma,shutil,sys; shutil.copyfileobj(lzma.open("/vendor/salt.tar.xz","rb"),sys.stdout.buffer)' | tar -xf - -C /opt/salt-proof
export PATH="/opt/salt-proof/salt:$PATH"
for tool in salt-master salt-minion salt-api salt-key; do "$tool" --version; done > /run/salt-proof/versions.txt
mkdir -p /fixture/fileserver/script/ops-proof /opt/hiops/files/salt-ops
cp /fixture/hello.sh /fixture/fileserver/script/ops-proof/hello.sh
chmod 0644 /fixture/fileserver/script/ops-proof/hello.sh
cp /fixture/collected.bin /opt/hiops/files/salt-ops/collected.bin
chmod 0644 /opt/hiops/files/salt-ops/collected.bin
ln -s /opt/hiops/files/salt-ops/collected.bin /opt/hiops/files/salt-ops/linked.bin
mkfifo /opt/hiops/files/salt-ops/pipe.bin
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
   if test -s "$log"; then tail -n 10 "$log"; fi
  done
 fi
}
trap stop EXIT
trap 'exit 0' INT TERM
for attempt in $(seq 1 100); do
 if test -s /run/salt-proof/master/pki/minions_pre/liveops-salt-proof-minion; then break; fi
 kill -0 "$master" "$minion"
 sleep .25
done
salt-key -c /run/salt-proof/master -a liveops-salt-proof-minion -y > /run/salt-proof/key.log 2>&1
salt-api -c /run/salt-proof/master -l warning > /run/salt-proof/api.log 2>&1 &
api=$!
wait "$api"
'''

READY = r'''
import json,ssl,urllib.request
with open("/fixture/private.json") as f:
    config=json.load(f)
cert=ssl.create_default_context(cafile="/fixture/server.crt")
def post(path,body,token=""):
    headers={"Content-Type":"application/json","Accept":"application/json"}
    if token:
        headers["X-Auth-Token"]=token
    req=urllib.request.Request(config["baseURL"]+path,data=json.dumps(body).encode(),headers=headers)
    with urllib.request.urlopen(req,context=cert,timeout=4) as reply:
        assert reply.status == 200
        return json.load(reply)
value=post("/login",{"username":config["username"],"password":config["password"],"eauth":"pam"})
token=value["return"][0]["token"]
minion=config["minionId"]
reply=post("/",[{"client":"local","fun":"test.ping","tgt_type":"list","tgt":[minion]}],token)
assert reply=={"return":[{minion:True}]}
'''


def checked(args, *, timeout=25, data=None):
    result = subprocess.run(args, input=data, capture_output=True, timeout=timeout)
    if result.returncode != 0:
        operation = args[3] if args[:3] == [*DOCKER] else args[0]
        raise RuntimeError(f"{operation} failed with exit status {result.returncode}")
    return result.stdout


def digest(filename):
    value = sha256()
    with filename.open("rb") as stream:
        for block in iter(lambda: stream.read(1 << 20), b""):
            value.update(block)
    return value.hexdigest()


def prepare_pam_account(folder, password, image):
    fields = {}
    for filename in ("passwd", "shadow"):
        args = [*DOCKER, "run", "--rm", "--pull=never", "--read-only", "--network=none", "--entrypoint", "cat", image, "/etc/" + filename]
        fields[filename] = checked(args).decode().rstrip("\n")
    encoded = checked(["openssl", "passwd", "-6", "-stdin"], data=(password + "\n").encode()).decode().strip()
    (folder / "passwd").write_text(fields["passwd"] + "\nsaltproof:x:23456:65534::/nonexistent:/usr/sbin/nologin\n")
    days = int(time.time()) // 86400
    (folder / "shadow").write_text(fields["shadow"] + f"\nsaltproof:{encoded}:{days}:0:99999:7:::\n")


def readonly_mounts(folder):
    paths = (
        "/opt/hiops/files:rw,nosuid,nodev,mode=0755,size=16m", "/fixture/fileserver:rw,nosuid,nodev,mode=0700,size=16m",
        "/run:rw,nosuid,nodev,mode=0755,size=64m", "/tmp:rw,exec,nosuid,nodev,mode=1777,size=32m",
        "/opt/salt-proof:rw,exec,nosuid,nodev,mode=0755,size=384m", "/root/.local:rw,nosuid,nodev,mode=0700,size=16m",
        "/var/cache/salt:rw,nosuid,nodev,mode=0755,size=64m", "/var/log/salt:rw,nosuid,nodev,mode=0755,size=16m",
    )
    options = ["--read-only"]
    for path in paths:
        options.extend(("--tmpfs", path))
    for name in ("passwd", "shadow"):
        options.extend(("--volume", f"{folder / name}:/etc/{name}:ro"))
    return options


def prepare(folder, password, image):
    (folder / "fileserver").mkdir()
    (folder / "private.json").write_text(json.dumps({
        "baseURL": "https://127.0.0.1:8443", "username": "saltproof", "password": password,
        "minionId": MINION, "scriptDigest": sha256(SCRIPT_BODY).hexdigest(), "collectDigest": sha256(COLLECT_BODY).hexdigest(),
    }))
    (folder / "hello.sh").write_bytes(SCRIPT_BODY)
    (folder / "collected.bin").write_bytes(COLLECT_BODY)
    (folder / "boot").write_text(BOOT)
    prepare_pam_account(folder, password, image)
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
netapi_enable_clients:
  - local
  - local_async
  - runner
rest_cherrypy:
  host: 127.0.0.1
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
      - '{MINION}':
        - '^test\.ping$'
        - '^cp\.hash_file$'
        - '^cp\.push$'
        - '^cmd\.run_all$'
        - '^cmd\.script$'
        - '^file\.stats$'
        - '^hashutil\.base64_encodefile$'
        - '^grains\.item$'
        - '^status\.diskusage$'
      - '@runner':
        - '^jobs\.lookup_jid$'
""")
    (folder / "minion").write_text(f"""id: {MINION}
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
    checked(["openssl", "req", "-new", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=Salt ops integration fixture",
             "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", folder / "server.key", "-out", folder / "server.crt"])


def run(args):
    if (platform.system(), platform.machine()) != ("Linux", "x86_64"):
        raise RuntimeError("Salt 3008.6 onedir integration requires Linux x86-64")
    archive = args.archive.resolve(strict=True)
    binary = args.test_binary.resolve(strict=True)
    if digest(archive) != ARCHIVE_SHA256:
        raise RuntimeError("archive SHA-256 mismatch")
    container = "liveops-salt-ops-int-" + secrets.token_hex(7)
    password = secrets.token_hex(12)

    def stop_container():
        subprocess.run([*DOCKER, "stop", "--time", "2", container], capture_output=True, timeout=10)
        subprocess.run([*DOCKER, "container", "rm", container], capture_output=True, timeout=10)

    with ExitStack() as cleanup:
        work = Path(cleanup.enter_context(tempfile.TemporaryDirectory(prefix="liveops-salt-ops-int-")))
        fixture, vendor = work / "fixture", work / "vendor"
        fixture.mkdir()
        vendor.mkdir()
        shutil.copyfile(archive, vendor / "salt.tar.xz")
        installed_binary = work / "go-ops-test"
        shutil.copyfile(binary, installed_binary)
        installed_binary.chmod(0o700)
        prepare(fixture, password, args.image)
        cleanup.callback(stop_container)
        checked([*DOCKER, "run", "--detach", "--pull=never", "--network=none", "--name", container, *readonly_mounts(fixture),
                 "--volume", f"{fixture}:/fixture:ro", "--volume", f"{vendor}:/vendor:ro", "--volume", f"{installed_binary}:/go-ops-test:ro",
                 args.image, "sh", "/fixture/boot"])
        end = time.monotonic() + 65
        while time.monotonic() < end:
            ready = subprocess.run([*DOCKER, "exec", container, "python3", "-c", READY], capture_output=True, timeout=12)
            if ready.returncode == 0:
                break
            time.sleep(.35)
        else:
            raise RuntimeError("Salt 3008.6 ops fixture did not become ready")
        test = subprocess.run([*DOCKER, "exec", "-e", "HIOPS_TEST_SALT_OPS_CONFIG=/fixture/private.json",
                               "-e", "SSL_CERT_FILE=/fixture/server.crt", container, "/go-ops-test",
                               "-test.run=^TestSaltOpsReal30086$", "-test.v"], capture_output=True, timeout=70)
        output = (test.stdout + test.stderr).replace(password.encode(), b"[redacted]")
        sys.stdout.buffer.write(output)
        sys.stdout.buffer.flush()
        if test.returncode != 0 or b"--- PASS: TestSaltOpsReal30086" not in output:
            raise RuntimeError("compiled Go test did not pass inside the Salt ops container")


if __name__ == "__main__":
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--test-binary", type=Path, required=True)
    parser.add_argument("--image", default="python:3.11-slim-bookworm")
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, lambda *_: sys.exit("interrupted"))
    signal.signal(signal.SIGINT, lambda *_: sys.exit("interrupted"))
    try:
        run(args)
    except (OSError, RuntimeError, subprocess.TimeoutExpired) as error:
        sys.exit(str(error))
