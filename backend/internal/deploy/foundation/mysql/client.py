MARIA = ENGINE == "mariadb"
USER = os.environ[ENGINE.upper() + "_USER"]
CLIENT = "mariadb" if MARIA else "mysql"
ADMIN = "mariadb-admin" if MARIA else "mysqladmin"
SERVER = "mariadbd" if MARIA else "mysqld"


def sql_env(runtime):
    env = service_env(runtime)
    if runtime is not None:
        env["HOME"] = str(runtime)
    return env


def sql_ready(runtime):
    config = runtime / "client.cnf" if runtime is not None else HOME / f".config/hiops/{ENGINE}-{PORT}.cnf"
    require(config.is_file(), "请在节点准备检查账号的客户端配置")
    owned(config)
    query = "SELECT 1,VERSION(),@@GLOBAL.read_only,@@datadir"
    result = invoke([command(runtime, CLIENT), "--defaults-file=" + str(config),
                     "--protocol=tcp", "--host=" + HOST, "--port=" + str(PORT), "--user=" + USER,
                     "--batch", "--skip-column-names", "--connect-timeout=5", "--execute=" + query],
                    "登录或只读查询失败，请检查服务端口、本机账号及客户端配置", sql_env(runtime))
    row = result.stdout.decode("utf-8", "replace").strip().split("\t")
    require(len(row) == 4 and row[0] == "1" and row[2] == "0", "需要可写的数据库主实例")
    require(("MariaDB" in row[1]) == MARIA and row[1].split(".")[:2] == VERSION.split(".")[:2],
            "实际数据库类型或主版本与方案不符")
    if runtime is not None:
        require(Path(row[3]).resolve() == runtime / "data", "实际数据库与实例目录不符")
    print(ENGINE, row[1], "SELECT 1 OK on", PORT)
