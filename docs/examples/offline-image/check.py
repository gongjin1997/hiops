import os
import subprocess

tag, digest = os.environ["IMAGE_REF"].split("@")
pinned = tag.rsplit(":", 1)[0] + "@" + digest
rows = subprocess.check_output(["/opt/hiops/kubernetes/bin/ctr", "-n", "k8s.io", "images", "ls"],
                               text=True).splitlines()
installed = {parts[0]: parts[2] for row in rows if len(parts := row.split()) > 2}
if not all(installed.get(key) == digest for key in (tag, pinned)):
    raise SystemExit("containerd 中缺少镜像或摘要不一致")
print("已核对本机容器镜像", pinned)
