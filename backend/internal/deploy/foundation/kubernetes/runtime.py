SOCKET = "unix:///run/containerd/containerd.sock"


def services():
    write_once(CRI, f"""version = 4
[plugins.'io.containerd.cri.v1.images'.pinned_images]
  sandbox = '{PREFIX}pause:3.10.2'
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
  SystemdCgroup = true
[plugins.'io.containerd.cri.v1.runtime'.cni]
  bin_dirs = ['{BIN}']
""")
    write_once(UNITS / "containerd.service", f"""[Unit]
Description=HiOps Kubernetes container runtime
After=network.target

[Service]
Type=notify
Environment=PATH={BIN}:{PATH}
ExecStart={BIN}/containerd --config {CRI}
Delegate=yes
KillMode=process
Restart=always
RestartSec=5
TasksMax=infinity
LimitNOFILE=infinity
OOMScoreAdjust=-999

[Install]
WantedBy=multi-user.target
""", 0o644)
    write_once(UNITS / "kubelet.service", f"""[Unit]
Description=HiOps Kubernetes node
Wants=network-online.target containerd.service
After=containerd.service network-online.target
StartLimitIntervalSec=0

[Service]
Environment=PATH={BIN}:{PATH}
EnvironmentFile=-/var/lib/kubelet/kubeadm-flags.env
ExecStart={BIN}/kubelet --bootstrap-kubeconfig=/etc/kubernetes/bootstrap-kubelet.conf --kubeconfig=/etc/kubernetes/kubelet.conf --config=/var/lib/kubelet/config.yaml $KUBELET_KUBEADM_ARGS
Restart=always
RestartSec=10
Delegate=yes

[Install]
WantedBy=multi-user.target
""", 0o644)
    call(["systemctl", "daemon-reload"], "无法加载系统服务")
    call(["systemctl", "enable", "containerd", "kubelet"], "无法启用容器服务")
    call(["systemctl", "start", "containerd"], "containerd 启动失败，请核对服务日志", 120)


def imported():
    table = call(["ctr", "-n", "k8s.io", "images", "ls"], "无法读取 containerd 镜像清单")
    return {parts[0]: parts[2] for row in table.decode().splitlines()
            if len(parts := row.split()) > 2 and parts[0].startswith(PREFIX)}


def ensure_images(manifest):
    lines = call(["kubeadm", "config", "images", "list", "--image-repository", PREFIX.rstrip("/"),
                  "--kubernetes-version", "v" + VERSION], "无法读取 kubeadm 镜像需求")
    expected = manifest["images"]
    require(set(lines.decode().splitlines()) == expected.keys(), "介质与 kubeadm 使用的镜像不一致")
    current = imported()
    for name, digest in expected.items():
        require(current.get(name, digest) == digest, f"已有镜像标签指向不同内容 {name}")
    archive = ROOT / "images.tar"
    if expected.keys() - current.keys():
        require(archive.is_file(), "已导入的镜像有缺失，请先从同一介质恢复镜像")
        call(["ctr", "-n", "k8s.io", "images", "import", "--local", str(archive)],
             "离线镜像导入失败，请检查磁盘、overlayfs 和 containerd 日志", 600)
        current = imported()
    require(expected.items() <= current.items(), "导入后的 OCI 镜像摘要不符")
    data = call(["crictl", "--runtime-endpoint", SOCKET, "images", "-o", "json"], "CRI 服务尚未就绪")
    tags = {tag for img in json.loads(data)["images"] for tag in img.get("repoTags", [])}
    require(expected.keys() <= tags, "容器运行时尚未识别全部离线镜像")
    archive.unlink(missing_ok=True)
