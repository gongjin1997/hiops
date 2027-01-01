# Shared by the signed install and check scripts. No shell and no inherited
# credentials. Only the selected node account can use a managed instance.
import json
import os
import pwd
import re
import stat
import subprocess
import sys
from pathlib import Path


def require(ok, message):
    if not ok:
        sys.exit(message)


def managed_runtime(root, engine, port):
    marker = root / "hiops.json"
    if not os.path.lexists(str(marker)):
        require(not os.environ.get("SERVICE_DIR"), "指定目录没有本地实例。接入外部实例时请留空")
        return None
    owned(root, directory=True)
    owned(marker)
    settings = json.loads(marker.read_text("utf-8"))
    require(settings.get("engine") == engine and settings.get("port") == port,
            "实例类型或服务端口与本地登记不符")
    runtime = root / "instance"
    owned(runtime, directory=True)
    return runtime


def instance_dir(name, port):
    require(sys.version_info >= (3, 8), "请为执行节点准备 Python 3.8 或更高版本")
    require(os.geteuid() != 0, "请使用非 root 服务账号")
    require(1024 <= port <= 65535, "服务端口须为 1024 到 65535")
    home = Path(pwd.getpwuid(os.geteuid()).pw_dir)
    value = os.environ.get("SERVICE_DIR")
    dest = Path(value) if value else home / ".local/share/hiops" / (name + "-" + str(port))
    require(dest.is_absolute() and dest != Path("/") and dest == dest.resolve()
            and re.fullmatch(r"/[a-zA-Z0-9_./-]+", str(dest)), "请选择实际的绝对目录，不能包含符号链接")
    return dest


def owned(path, directory=False):
    st = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    require(kind(st.st_mode) and st.st_uid == os.geteuid() and not st.st_mode & 0o077,
            "实例目录或凭据须归执行账号所有，且只允许该账号访问")


def invoke(command, reason, env=None, timeout=30, accepted=(0,)):
    try:
        result = subprocess.run([str(part) for part in command], env=env, cwd="/",
                                stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                stderr=subprocess.DEVNULL, timeout=timeout)
    except (OSError, subprocess.TimeoutExpired):
        sys.exit(reason)
    require(result.returncode in accepted, reason)
    return result
