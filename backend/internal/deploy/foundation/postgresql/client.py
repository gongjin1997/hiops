# A managed instance stores its local connection file outside the database.
# For an existing instance use the execution account's normal libpq setup.
import shutil

PORT = int(os.environ["PG_PORT"])
HOST = os.environ["PG_HOST"]
USER = os.environ["PG_USER"]
ROOT = instance_dir("postgresql", PORT)
VERSION = "@PG_VERSION@"
require(HOST == "127.0.0.1", "仅适用于本机 PostgreSQL")


def pg_command(runtime, name):
    if runtime is None:
        path = shutil.which(name)
        require(path, "接入已有实例需要在执行账号的系统路径提供 " + name)
        return path
    relative = Path((runtime / "bindir").read_text(encoding="utf-8"))
    require(not relative.is_absolute() and ".." not in relative.parts, "安装程序目录记录无效")
    return runtime / "program" / relative / name


def pg_env(runtime):
    home = Path(pwd.getpwuid(os.geteuid()).pw_dir)
    env = {"HOME": str(home), "PATH": "/usr/bin:/bin", "LC_ALL": "C",
           "PGCONNECT_TIMEOUT": "5", "PGSSLMODE": "prefer"}
    if runtime is not None:
        # Optional ABI-matched libraries provided with the server package.
        lib = runtime / "program" / "lib"
        if lib.is_dir():
            env["LD_LIBRARY_PATH"] = str(lib)
        env["PGPASSFILE"] = str(runtime / "pgpass")
    return env
