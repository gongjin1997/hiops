import fcntl
import hashlib
import platform
import re
import shutil
import stat
import tarfile
import tempfile


PROGRAMS = frozenset(("crictl", "ctr", "containerd", "containerd-shim-runc-v2", "runc", "kubeadm", "kubelet",
                      "kubectl", "etcdctl", "etcdutl", "host-local", "loopback", "bridge", "portmap"))


def protected(path, directory=False):
    st = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    require(kind(st.st_mode) and path.resolve() == path and st.st_uid == 0 and not st.st_mode & 0o022,
            f"{path} 必须由 root 管理，不允许符号链接或其他账号写入")


def media(instance):
    source = Path(os.environ["HIOPS_ARTIFACT_DIR"])
    require(source.is_absolute() and source.parent.name == instance and re.fullmatch("[a-f0-9]{64}", source.name),
            "安装介质暂存目录与实例不符")
    files = list(source.iterdir())
    require(len(files) == 1, "每个平台只选择一个 scripts/kubernetes-media 生成的安装包")
    protected(files[0])
    return files[0]


def verify_manifest(manifest, arch):
    require(manifest.get("version") == VERSION and manifest.get("arch") == arch,
            "Kubernetes 安装包的版本或处理器架构与节点不符")
    require(manifest["files"].keys() == PROGRAMS | {"images.tar"}, "安装包的程序清单不完整")
    require(len(manifest["images"]) == 7 and all(
        key.startswith(PREFIX) and re.fullmatch("sha256:[0-9a-f]{64}", value)
        for key, value in manifest["images"].items()), "镜像清单缺失或格式错误")


def unpack(package, arch, dest):
    # The platform has pinned the outer bytes. Enforce the exact flat layout
    # and the per-file lock before any binary or container image is used.
    (dest / "bin").mkdir()
    with tarfile.open(package, "r:gz") as archive:
        first = archive.next()
        require(first and first.isreg() and first.name == "manifest.json", "请用 scripts/kubernetes-media 制作安装包")
        manifest = json.load(archive.extractfile(first))
        verify_manifest(manifest, arch)
        files = dict(manifest["files"])
        while True:
            entry = archive.next()
            if not entry:
                break
            require(entry.isreg() and entry.name in files, "离线包包含未声明、重复或类型不符的文件")
            item = files.pop(entry.name)
            require(item["bytes"] == str(entry.size) and entry.size > 0, "离线文件大小不符")
            target = (dest / "bin" if entry.name in PROGRAMS else dest) / entry.name
            digest = hashlib.sha256()
            with target.open("xb") as out, archive.extractfile(entry) as stream:
                for block in iter(lambda: stream.read(1024 * 1024), b""):
                    digest.update(block)
                    out.write(block)
            require(item["sha256"] == digest.hexdigest(), f"文件摘要不符 {entry.name}")
            if entry.name in PROGRAMS:
                target.chmod(0o700)
        require(not files, "安装包缺少文件，请核对离线介质")
    return manifest


def write_once(path, data, mode=0o600):
    body = data.encode()
    if os.path.lexists(path):
        protected(path)
        require(path.read_bytes() == body, f"已有文件内容不同，保留原文件 {path}")
        return
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o755)
    protected(path.parent, True)
    with tempfile.NamedTemporaryFile(dir=path.parent) as tmp:
        tmp.write(body)
        tmp.flush()
        os.fchmod(tmp.fileno(), mode)
        os.link(tmp.name, path)


def claim(settings, package, arch):
    record = "installation.json"
    if os.path.lexists(ROOT):
        protected(ROOT, True)
        require((ROOT / record).is_file(), f"目录 {ROOT} 已存在，无法确认归属")
        protected(ROOT / record)
        state = json.loads((ROOT / record).read_text())
        require(state["settings"] == settings, "主机已用于其他实例或参数已变化，保留现有集群")
        verify_manifest(state["manifest"], arch)
        return state["manifest"]
    ROOT.parent.mkdir(mode=0o755, exist_ok=True, parents=True)
    protected(ROOT.parent, True)
    with tempfile.TemporaryDirectory(dir=ROOT.parent) as staging:
        dest = Path(staging) / "installation"
        dest.mkdir(mode=0o700)
        manifest = unpack(package, arch, dest)
        write_once(dest / record, json.dumps({"settings": settings, "manifest": manifest}, sort_keys=True))
        dest.rename(ROOT)
    return manifest
