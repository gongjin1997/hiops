# An installation owns exactly one new directory. An interrupted first run
# may resume only with the same instance ID, settings and verified input.
import fcntl
import hashlib
import shutil
import socket
import tarfile
import tempfile
from pathlib import PurePosixPath


def verify_media():
    source = Path(os.environ["HIOPS_ARTIFACT_DIR"])
    require(source.is_absolute() and source.is_dir() and source == source.resolve()
            and source.parent.name == os.environ["INSTANCE_ID"], "安装暂存目录与实例不符")
    digest = hashlib.sha256()
    files = sorted(source.iterdir(), key=lambda p: p.name.encode("utf-8"))
    require(files, "没有可安装的介质")
    for path in files:
        owned(path)
        sha = hashlib.sha256()
        with path.open("rb") as f:
            for chunk in iter(lambda: f.read(1024 * 1024), b""):
                sha.update(chunk)
        digest.update((sha.hexdigest() + "  " + path.name + "\n").encode("utf-8"))
    require(digest.hexdigest() == source.name, "安装介质已变化，请核对分发记录")
    return source, files


def unpack(files, dest, member=None):
    # Only regular files in a newly created directory. No archive path may
    # replace another dependency, traverse a link or escape the installation.
    dest.mkdir(mode=0o700)
    for package in files:
        if member is None:
            require(package.name.endswith(".tar.gz"), "请用 scripts/artifacts pack 准备程序和离线依赖")
        else:
            require(len(files) == 1 and package.name.endswith((".tgz", ".tar.gz")),
                    "此方案只需要一个完整的官方程序包")
        with tarfile.open(str(package), "r|gz") as tar:
            for entry in tar:
                path = PurePosixPath(entry.name)
                require(path.parts and not path.is_absolute() and ".." not in path.parts
                        and "\\" not in entry.name and entry.name.isprintable(),
                        "离线包中的路径不符合要求")
                # Some official archives also ship symlinks and auxiliary
                # commands. Extract only the exact regular file requested.
                if member is not None and path != member:
                    continue
                target = dest.joinpath(*path.parts)
                if entry.isdir() and member is None:
                    target.mkdir(mode=0o700, parents=True, exist_ok=True)
                    continue
                require(entry.isreg() and entry.size >= 0, "离线包不能含链接或特殊文件")
                require(entry.size <= shutil.disk_usage(dest).free, "安装目录所在磁盘空间不足")
                target.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
                with tar.extractfile(entry) as src, target.open("xb") as out:
                    shutil.copyfileobj(src, out, 1024 * 1024)
                    require(out.tell() == entry.size, "离线包截断")
                target.chmod(0o700 if entry.mode & 0o111 else 0o600)
    if member is not None:
        require((dest / member).is_file(), "官方安装包中未找到指定程序，请核对版本")


def available(port):
    try:
        with socket.socket() as sock:
            # Match the server's bind behaviour. Closed connections in
            # TIME_WAIT must not block an immediate restart after a stop.
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            sock.bind(("127.0.0.1", port))
            sock.listen(1)
    except OSError:
        sys.exit("服务端口已占用。如服务已存在，请选择接入已有")


def running_process(pidfile, binary):
    if not pidfile.is_file() or pidfile.is_symlink():
        return False
    try:
        pid = str(int(pidfile.read_text().strip()))
        return Path("/proc", pid, "exe").resolve(strict=True) == binary
    except FileNotFoundError:
        return False


def program(folder, name):
    matches = [p for p in folder.rglob(name) if p.is_file() and os.access(p, os.X_OK)]
    require(len(matches) == 1, "离线包须包含唯一可执行程序 " + name)
    return matches[0]


def user_unit(stage, settings, command, environment, signal="SIGTERM"):
    # Optional handoff after initial acceptance. Never modify system services
    # or the account's startup settings as a side effect of installation.
    args = list(map(str, command))
    for word in args + list(environment.values()):
        require(re.fullmatch(r"[a-zA-Z0-9_./=:+-]+", word), "服务路径包含无法写入启动单元的字符")
    name = "hiops-{}-{}".format(settings["engine"], settings["port"])
    with (stage / (name + ".service")).open("x", encoding="utf-8") as f:
        print("[Unit]", "Description=" + name, "[Service]", "Type=simple", "UMask=0077", sep="\n", file=f)
        for key, value in environment.items():
            print("Environment=" + key + "=" + value, file=f)
        print("ExecStart=" + " ".join(args), "KillSignal=" + signal, "Restart=on-failure",
              "RestartSec=5", "TimeoutStopSec=180", "[Install]", "WantedBy=default.target", sep="\n", file=f)


def install(root, settings, initialize, start, member=None):
    try:
        install_locked(root, settings, initialize, start, member)
    except (EOFError, tarfile.TarError):
        sys.exit("安装包损坏，请检查 tar.gz 内容")
    except BlockingIOError:
        sys.exit("同一个实例目录已有安装正在进行")
    except FileExistsError:
        sys.exit("安装包包含重名文件或目录冲突，请检查离线依赖")
    except (ValueError, OSError) as error:
        sys.exit("安装文件不可用，请检查目录权限、磁盘空间和介质内容：" + type(error).__name__)


def install_locked(root, settings, initialize, start, member):
    os.umask(0o077)
    source, files = verify_media()
    identity = dict(settings, instance=os.environ["INSTANCE_ID"], media=source.name)
    if not root.exists():
        available(settings["port"])
    try:
        root.mkdir(mode=0o700, parents=True)
        new = True
    except FileExistsError:
        new = False
    owned(root, directory=True)
    lock = os.open(str(root), os.O_DIRECTORY | os.O_NOFOLLOW)
    marker = root / "hiops.json"
    runtime = root / "instance"
    claimed = False
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if new:
            with marker.open("x", encoding="utf-8") as out:
                claimed = True
                json.dump(identity, out, sort_keys=True)
        else:
            require(marker.is_file(), "已有目录未登记为本地实例，请选择新目录")
            owned(marker)
            require(json.loads(marker.read_text("utf-8")) == identity,
                    "已有目录不属于本次安装。请接入已有服务或选择新目录")
        if not os.path.lexists(str(runtime)):
            available(settings["port"])
            with tempfile.TemporaryDirectory(dir=str(root), prefix=".prepare-") as temp:
                stage = Path(temp) / "instance"
                stage.mkdir(mode=0o700)
                unpack(files, stage / "program", member)
                initialize(stage, runtime, settings)
                stage.rename(runtime)
        owned(runtime, directory=True)
        start(runtime)
    finally:
        # No running service or database yet. A corrected set of packages
        # can start afresh; never delete a directory containing other files.
        if claimed and list(root.iterdir()) == [marker]:
            marker.unlink()
            root.rmdir()
        os.close(lock)
