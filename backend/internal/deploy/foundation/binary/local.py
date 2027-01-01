# Local services use their own account, client libraries and instance tree.
import shutil

ENGINE = "@ENGINE@"
VERSION = "@VERSION@"
PORT = int(os.environ["@PREFIX@_PORT"])
HOST = os.environ["@PREFIX@_HOST"]
ROOT = instance_dir(ENGINE, PORT)
HOME = Path(pwd.getpwuid(os.geteuid()).pw_dir)
require(HOST == "127.0.0.1", "仅适用于本机服务")


def service_env(runtime):
    env = {"HOME": str(HOME), "PATH": "/usr/bin:/bin", "LC_ALL": "C"}
    if runtime is not None:
        lib = runtime / "program" / "lib"
        if lib.is_dir():
            env["LD_LIBRARY_PATH"] = str(lib)
    return env


def command(runtime, name):
    if runtime is None:
        path = shutil.which(name)
        require(path, "接入已有实例需要在执行账号的系统路径提供 " + name)
        return path
    relative = Path((runtime / "bindir").read_text(encoding="utf-8"))
    require(not relative.is_absolute() and ".." not in relative.parts, "安装程序目录记录无效")
    return runtime / "program" / relative / name
