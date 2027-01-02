import json
import os
import platform
import subprocess
import tarfile
from pathlib import Path

tag, digest = os.environ["IMAGE_REF"].split("@")
repo, version = tag.rsplit(":", 1)
pinned = repo + "@" + digest
archive, = Path(os.environ["HIOPS_ARTIFACT_DIR"]).iterdir()
if archive.is_symlink() or not archive.is_file():
    raise SystemExit("需要单个 OCI 镜像归档文件")
with tarfile.open(archive, mode="r|*") as package:
    manifests = []
    for item in package:
        if item.name == "index.json" and item.isfile():
            manifests.extend(json.load(package.extractfile(item))["manifests"])
    if len(manifests) != 1 or manifests[0]["digest"] != digest:
        raise SystemExit("离线包须仅包含一个与声明摘要一致的镜像")
    labels = manifests[0].get("annotations", {})
    if (labels.get("io.containerd.image.name") != tag or
            labels.get("org.opencontainers.image.ref.name") != version):
        raise SystemExit("包内镜像名称、标签与登记值不符")

ctr = ["/opt/hiops/kubernetes/bin/ctr", "-n", "k8s.io", "images"]
rows = subprocess.check_output(ctr + ["ls"], text=True).splitlines()
installed = {parts[0]: parts[2] for row in rows if len(parts := row.split()) > 2}
for key in (tag, pinned):
    if installed.get(key, digest) != digest:
        raise SystemExit("同名镜像的摘要不同，请使用新标签")
if tag not in installed or pinned not in installed:
    arch = {"aarch64": "arm64", "x86_64": "amd64"}[platform.machine()]
    args = ctr + ["import", "--local", "--digests", "--base-name", repo, "--platform", "linux/" + arch]
    if archive.name.endswith((".tgz", ".tar.gz")):
        with subprocess.Popen(["gzip", "-dc", "--", str(archive)], stdout=subprocess.PIPE) as stream:
            try:
                subprocess.run(args + ["-"], stdin=stream.stdout, check=True)
            finally:
                stream.stdout.close()
            if stream.wait():
                raise SystemExit("离线镜像解压失败")
    else:
        subprocess.run(args + [str(archive)], check=True)
    print("完成镜像导入", tag)
else:
    print("复用已有镜像", tag)
