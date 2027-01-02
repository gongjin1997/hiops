require(present(), "containerd 中缺少镜像标签或摘要引用")
cri = [str(bin_dir / "crictl"), "--runtime-endpoint", "unix:///run/containerd/containerd.sock"]
images = json.loads(subprocess.check_output(cri + ["images", "-o", "json"], timeout=60))
require(any(tag in (item.get("repoTags") or []) and pinned in (item.get("repoDigests") or [])
            for item in images.get("images", [])), "Kubernetes 容器运行时还不能按该标签和摘要使用镜像")
print("已核对本机容器镜像", pinned)
