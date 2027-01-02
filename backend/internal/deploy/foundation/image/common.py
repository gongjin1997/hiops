import json
import os
from pathlib import Path
import subprocess

bin_dir = Path("/opt/hiops/kubernetes/bin")
ctr = [str(bin_dir / "ctr"), "-n", "k8s.io", "images"]
tag, digest = os.environ["IMAGE_REF"].split("@")
repo, version = tag.rsplit(":", 1)
pinned = repo + "@" + digest


def require(ok, reason):
    if not ok:
        raise SystemExit(reason)


def present():
    rows = subprocess.check_output(ctr + ["ls"], text=True, timeout=60).splitlines()
    installed = {parts[0]: parts[2] for row in rows if len(parts := row.split()) > 2}
    for key in (tag, pinned):
        require(installed.get(key, digest) == digest, "同名镜像的摘要不同，请使用新标签")
    return tag in installed and pinned in installed
