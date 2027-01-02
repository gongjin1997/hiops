import fcntl
import hashlib
import platform
import re
import tarfile


def metadata(pack, info, descriptor=None):
    data = pack.extractfile(info).read()
    if descriptor:
        require(len(data) == descriptor["size"] and
                "sha256:" + hashlib.sha256(data).hexdigest() == descriptor["digest"],
                "镜像描述与包内文件不符")
    return json.loads(data)


def verify(stream, arch):
    # Keep the reader on a single open file. Metadata can follow the layers.
    with tarfile.open(fileobj=stream, mode="r:*") as pack:
        names = set()
        docs = {}
        for entry in pack:
            name = entry.name
            require(name not in names and
                    (entry.isdir() and name in ("blobs", "blobs/sha256") or
                     entry.isfile() and (name in ("oci-layout", "index.json", "manifest.json", "repositories") or
                                         re.fullmatch("blobs/sha256/[0-9a-f]{64}", name))),
                    "仅支持单个 OCI 镜像，归档中有重复或不支持的条目")
            names.add(name)
            if not name.startswith("blobs") and entry.isfile():
                docs[name] = metadata(pack, entry)
            if name == "blobs/sha256/" + digest[7:]:
                manifest_entry = entry
        require(docs.get("oci-layout", {}).get("imageLayoutVersion") == "1.0.0", "请使用 OCI 格式的镜像归档")
        indexes = docs["index.json"]["manifests"]
        require(len(indexes) == 1 and indexes[0]["digest"] == digest and
                "blobs/sha256/" + digest[7:] in names, "离线包须仅包含一个与声明摘要一致的镜像")
        labels = indexes[0].get("annotations", {})
        require(labels.get("io.containerd.image.name") == tag and
                labels.get("org.opencontainers.image.ref.name") == version, "包内镜像名称、标签与登记值不符")
        if "manifest.json" in docs:
            legacy = docs["manifest.json"]
            require(len(legacy) == 1 and legacy[0]["RepoTags"] == [tag], "归档中还有其他镜像标签")
        if "repositories" in docs:
            repos = docs["repositories"]
            require(list(repos) == [repo] and list(repos[repo]) == [version], "归档中还有其他镜像名称")
        manifest = metadata(pack, manifest_entry, indexes[0])
        require(manifest["schemaVersion"] == 2 and "config" in manifest, "每种架构请使用独立的镜像归档")
        for blob in [manifest["config"], *manifest["layers"]]:
            require(re.fullmatch("sha256:[0-9a-f]{64}", blob["digest"]) and
                    pack.getmember("blobs/sha256/" + blob["digest"][7:]).size == blob["size"],
                    "归档缺少配置或镜像层，或内容大小不一致")
        info = manifest["config"]
        config = metadata(pack, pack.getmember("blobs/sha256/" + info["digest"][7:]), info)
        require(config["os"] == "linux" and config["architecture"] == arch, "镜像的系统或架构与当前节点不符")


def register(stream, arch):
    stream.seek(0)
    compressed = stream.read(2) == b"\x1f\x8b"
    stream.seek(0)
    args = ctr + ["import", "--local", "--digests", "--base-name", repo, "--platform", "linux/" + arch, "-"]
    if not compressed:
        subprocess.run(args, stdin=stream, check=True)
        return
    with subprocess.Popen(["gzip", "-dc"], stdin=stream, stdout=subprocess.PIPE) as gzip:
        try:
            subprocess.run(args, stdin=gzip.stdout, check=True)
        finally:
            gzip.stdout.close()
        require(gzip.wait() == 0, "离线镜像解压失败")


arch = {"aarch64": "arm64", "x86_64": "amd64"}.get(platform.machine())
require(arch, "不支持当前处理器架构")
# Serialize the tag check and the local import across simultaneous jobs.
with (bin_dir.parent / ".hiops-image.lock").open("a") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    if present():
        print("复用已有镜像", tag)
    else:
        files = list(Path(os.environ["HIOPS_ARTIFACT_DIR"]).iterdir())
        require(len(files) == 1 and not files[0].is_symlink() and files[0].is_file(), "请选择单个 OCI 镜像归档文件")
        with files[0].open("rb", buffering=0) as stream:
            try:
                verify(stream, arch)
            except (tarfile.TarError, OSError, EOFError, KeyError, ValueError, TypeError, AttributeError):
                raise SystemExit("OCI 归档不完整，请检查镜像清单、配置和镜像层") from None
            register(stream, arch)
        require(present(), "导入未生成正确的标签和镜像摘要引用")
        print("完成镜像导入", tag)
