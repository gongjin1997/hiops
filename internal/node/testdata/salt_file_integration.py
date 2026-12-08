#!/usr/bin/env python3
"""Run the tagged Go Salt file test in an offline container.

Inputs are the official pinned archive, a locally installed Debian-based
Python image, and a Linux amd64 Go test executable built with saltintegration.
The same executable can be built with -race.
"""

import argparse
from contextlib import ExitStack
from hashlib import sha256
import json
import os
from pathlib import Path
import platform
import re
import secrets
import shutil
import signal
import subprocess
import sys
import tempfile
import time


DOCKER = ("docker", "--host", "unix:///var/run/docker.sock")
ARCHIVE_SHA256 = "358fafbd598eee4854848068bd56dc718a1a955f8d6f56b983831bcaa3b82eda"
SOURCE = "salt://file/salt-jid/fixture.conf"
DESTINATION = "/opt/hiops/files/salt-jid/fixture.conf"
NEW_DESTINATION = "/opt/hiops/files/salt-jid/new/nested/fixture.conf"
DENIED_DESTINATION = "/opt/hiops/files/salt-jid/denied/nested/fixture.conf"
SYMLINK_DESTINATION = "/opt/hiops/files/salt-jid/linked/nested/fixture.conf"
FIFO_DESTINATION = "/opt/hiops/files/salt-jid/fifo/fixture.conf"
MINION = "liveops-salt-proof-minion"
DATA = b"[service]\nname=liveops-salt-jid-fixture\ninterval=30\n"

BOOT = r'''
set -eu
umask 022
mkdir -p /opt/salt-proof /run/salt-proof/master /run/salt-proof/minion
python3 -c 'import lzma,shutil,sys; shutil.copyfileobj(lzma.open("/vendor/salt.tar.xz","rb"),sys.stdout.buffer)' | tar -xf - -C /opt/salt-proof
export PATH="/opt/salt-proof/salt:$PATH"
for tool in salt-master salt-minion salt-api salt-key; do "$tool" --version; done > /run/salt-proof/versions.txt
mkdir -p /fixture/fileserver/file/salt-jid /opt/hiops/files/salt-jid/denied /run/salt-proof/linked-fixture
ln -s /run/salt-proof/linked-fixture /opt/hiops/files/salt-jid/linked
mkfifo /opt/hiops/files/salt-jid/fifo
cp /fixture/seed.conf /fixture/fileserver/file/salt-jid/fixture.conf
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
python3 -c 'from pathlib import Path; base=Path("/run/salt-proof"); a,b=(base.joinpath(p).read_bytes().strip() for p in ("master/pki/minions_pre/liveops-salt-proof-minion","minion/pki/minion.pub")); assert a==b and a.startswith(b"-----BEGIN PUBLIC KEY-----")'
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
        if any(line.startswith("saltproof:") for line in fields[filename].splitlines()):
            raise RuntimeError("local Python image already contains the fixture PAM identity")
    encoded = checked(["openssl", "passwd", "-6", "-stdin"], data=(password + "\n").encode()).decode().strip()
    if not encoded.startswith("$6$"):
        raise RuntimeError("could not prepare the temporary PAM credential")
    (folder / "passwd").write_text(fields["passwd"] + "\nsaltproof:x:23456:65534::/nonexistent:/usr/sbin/nologin\n")
    days = int(time.time()) // 86400
    (folder / "shadow").write_text(fields["shadow"] + f"\nsaltproof:{encoded}:{days}:0:99999:7:::\n")


def readonly_mounts(folder):
    paths = (
        "/opt/hiops/files:rw,nosuid,nodev,mode=0755,size=16m", "/fixture/fileserver:rw,nosuid,nodev,mode=0700,size=16m",
        "/run:rw,nosuid,nodev,mode=0755,size=64m", "/tmp:rw,nosuid,nodev,mode=1777,size=32m",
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
    (folder / "private.json").write_text(json.dumps({"baseURL": "https://127.0.0.1:8443", "username": "saltproof", "password": password,
        "source": SOURCE, "destination": DESTINATION, "digest": sha256(DATA).hexdigest(), "minionId": MINION}))
    (folder / "seed.conf").write_bytes(DATA)
    (folder / "boot").write_text(BOOT)
    prepare_pam_account(folder, password, image)
    destinations = (DESTINATION, NEW_DESTINATION, DENIED_DESTINATION, SYMLINK_DESTINATION, FIFO_DESTINATION)
    parents = {str(parent) for target in destinations for parent in Path(target).parents if str(parent).startswith("/opt/hiops/files")}
    metadata = "|".join(map(re.escape, sorted(parents | set(destinations))))
    approved_copies = "|".join(map(re.escape, (DESTINATION, NEW_DESTINATION)))
    approved_parents = "|".join(map(re.escape, ("/opt/hiops/files", "/opt/hiops/files/salt-jid", "/opt/hiops/files/salt-jid/new", "/opt/hiops/files/salt-jid/new/nested")))
    (folder / "master").write_text(rf"""interface: 127.0.0.1
pki_dir: /run/salt-proof/master/pki
cachedir: /run/salt-proof/master/cache
sock_dir: /run/salt-proof/master/sock
pidfile: /run/salt-proof/master/pid
log_file: /run/salt-proof/master/log
open_mode: false
auto_accept: false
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
        - '^cp\.hash_file$':
            args:
              - '^salt://file/salt-jid/fixture\.conf$'
        - '^cp\.get_file$':
            args:
              - '^salt://file/salt-jid/fixture\.conf$'
              - '^({approved_copies})$'
        - '^file\.stats$':
            args:
              - '^({metadata})$'
        - '^file\.readdir$':
            args:
              - '^({approved_parents})$'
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
    checked(["openssl", "req", "-new", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=Salt file integration fixture",
             "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", folder / "server.key", "-out", folder / "server.crt"])


def run(args):
    if (platform.system(), platform.machine()) != ("Linux", "x86_64"):
        raise RuntimeError("Salt 3008.6 onedir integration requires Linux x86-64")
    archive = args.archive.resolve(strict=True)
    binary = args.test_binary.resolve(strict=True)
    if digest(archive) != ARCHIVE_SHA256:
        raise RuntimeError("archive SHA-256 does not match the pinned Salt 3008.6 Linux x86-64 onedir artifact")
    installed = subprocess.run([*DOCKER, "image", "inspect", args.image], capture_output=True, timeout=20)
    if installed.returncode != 0:
        raise RuntimeError("Docker and the selected local Python image are required (this runner never pulls images)")
    container = "liveops-salt-integration-" + secrets.token_hex(7)
    password = secrets.token_hex(12)

    def stop_container():
        subprocess.run([*DOCKER, "stop", "--time", "2", container], capture_output=True, timeout=10)
        subprocess.run([*DOCKER, "container", "rm", container], capture_output=True, timeout=10)

    with ExitStack() as cleanup:
        work = Path(cleanup.enter_context(tempfile.TemporaryDirectory(prefix="liveops-salt-integration-")))
        fixture, vendor = work / "fixture", work / "vendor"
        fixture.mkdir()
        vendor.mkdir()
        # Copy to a private path so Docker volume arguments do not interpret
        # delimiters in an operator-provided filename.
        shutil.copyfile(archive, vendor / "salt.tar.xz")
        if digest(vendor / "salt.tar.xz") != ARCHIVE_SHA256:
            raise RuntimeError("archive changed while preparing fixture")
        installed_binary = work / "go-file-test"
        shutil.copyfile(binary, installed_binary)
        installed_binary.chmod(0o700)
        prepare(fixture, password, args.image)
        cleanup.callback(stop_container)
        checked([*DOCKER, "run", "--detach", "--pull=never", "--network=none", "--name", container, *readonly_mounts(fixture),
                 "--volume", f"{fixture}:/fixture:ro", "--volume", f"{vendor}:/vendor:ro", "--volume", f"{installed_binary}:/go-file-test:ro",
                 args.image, "sh", "/fixture/boot"])
        isolation = checked([*DOCKER, "inspect", "-f", "{{.HostConfig.NetworkMode}} {{.HostConfig.ReadonlyRootfs}}", container]).strip()
        if isolation != b"none true":
            raise RuntimeError("fixture requires an isolated network and read-only root")
        end = time.monotonic() + 65
        while time.monotonic() < end:
            ready = subprocess.run([*DOCKER, "exec", container, "python3", "-c", READY], capture_output=True, timeout=12)
            if ready.returncode == 0:
                break
            state = checked([*DOCKER, "inspect", "-f", "{{.State.Running}}", container]).strip()
            if state != b"true":
                logs = subprocess.run([*DOCKER, "logs", "--tail", "16", container], capture_output=True, timeout=10)
                emitted = (logs.stdout + logs.stderr).replace(password.encode(), b"[redacted]").decode(errors="replace").strip()
                raise RuntimeError("fixture stopped before Salt became ready\n" + emitted)
            time.sleep(.35)
        else:
            raise RuntimeError("Salt 3008.6 HTTPS and fixed Minion did not become ready")
        versions = checked([*DOCKER, "exec", container, "cat", "/run/salt-proof/versions.txt"]).decode().splitlines()
        tools = ("salt-master", "salt-minion", "salt-api", "salt-key")
        if len(versions) != len(tools) or any(not line.startswith(tool + " 3008.6 ") for tool, line in zip(tools, versions)):
            raise RuntimeError("fixture did not run the four pinned Salt 3008.6 programs")
        print(f"offline archive sha256={ARCHIVE_SHA256}; Go test sha256={digest(installed_binary)}", flush=True)
        print("isolated programs: " + ", ".join(versions), flush=True)
        print("root filesystem read-only; network isolated; test paths on private tmpfs", flush=True)
        test = subprocess.run([*DOCKER, "exec", "-e", "HIOPS_TEST_SALT_FILE_CONFIG=/fixture/private.json",
                               "-e", "SSL_CERT_FILE=/fixture/server.crt", container, "/go-file-test",
                               "-test.run=^TestRegisteredSaltFileReal30086$", "-test.v"], capture_output=True, timeout=70)
        output = (test.stdout + test.stderr).replace(password.encode(), b"[redacted]")
        sys.stdout.buffer.write(output)
        sys.stdout.buffer.flush()
        if test.returncode != 0 or b"--- PASS: TestRegisteredSaltFileReal30086" not in output:
            raise RuntimeError("compiled Go test did not pass inside the Salt container")


def interrupted(*_):
    raise RuntimeError("isolated Salt integration interrupted")


if __name__ == "__main__":
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--test-binary", type=Path, required=True)
    parser.add_argument("--image", default="python:3.11-slim-bookworm")
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGINT, interrupted)
    try:
        run(args)
    except (OSError, RuntimeError, subprocess.TimeoutExpired) as error:
        sys.exit(str(error))
