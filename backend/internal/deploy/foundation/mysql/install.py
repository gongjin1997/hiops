import secrets
import time


def verify_server(runtime):
    for name in (SERVER, CLIENT, "mysqladmin"):
        result = invoke([command(runtime, name), "--no-defaults", "--version"],
                        name + " 不可执行，请核对架构与运行库", sql_env(runtime))
        version = re.search(r"\bVer\s+([\d.]+)", result.stdout.decode("ascii", "replace"))
        require(version and version.group(1) == VERSION, "工具版本不符，需要 " + ENGINE + " " + VERSION)


def bootstrap(stage, password):
    base = stage / "program" / ENGINE
    init = stage / "init.sql"
    log = stage / "init.log"
    account = f"'{USER}'@'{HOST}'"
    try:
        with init.open("x", encoding="ascii") as sql:
            print(f"CREATE USER {account} IDENTIFIED BY '{password}';", file=sql)
            print(f"GRANT ALL PRIVILEGES ON *.* TO {account} WITH GRANT OPTION;", file=sql)
            print("ALTER USER 'root'@'localhost' ACCOUNT LOCK;", file=sql)
        invoke([command(stage, SERVER), "--no-defaults", "--initialize", "--skip-log-bin",
                "--basedir=" + str(base), "--datadir=" + str(stage / "data"),
                "--lc-messages-dir=" + str(base / "share"), "--plugin-dir=" + str(base / "lib/plugin"),
                "--init-file=" + str(init), "--log-error=" + str(log),
                "--secure-file-priv=NULL", "--mysqlx=OFF", "--character-set-server=utf8mb4"],
               "初始化失败，请核对离线包的 share、插件、运行库和磁盘空间", sql_env(stage), timeout=300)
    finally:
        init.unlink(missing_ok=True)
        # The server may have logged the temporary root password here.
        log.unlink(missing_ok=True)


def initialize(stage, target, settings):
    (stage / "bindir").write_text(ENGINE + "/bin", encoding="ascii")
    verify_server(stage)
    password = secrets.token_urlsafe(36) + "Az1!"
    bootstrap(stage, password)
    (stage / "data").chmod(0o700)
    base = target / "program" / ENGINE
    with (stage / "client.cnf").open("x", encoding="ascii") as config:
        print("[client]", "user=" + USER, "password=" + password,
              "protocol=tcp", "host=" + HOST, "port=" + str(PORT), sep="\n", file=config)
    with (stage / "server.cnf").open("x", encoding="utf-8") as config:
        print(f"""[mysqld]
basedir={base}
datadir={target}/data
lc-messages-dir={base}/share
plugin-dir={base}/lib/plugin
pid-file={target}/server.pid
socket=hiops.sock
log-error={target}/server.log
bind-address={HOST}
port={PORT}
character-set-server=utf8mb4
skip-name-resolve
mysqlx=OFF
secure-file-priv=NULL""", file=config)
    user_unit(stage, settings, [base / "bin" / SERVER, "--defaults-file=" + str(target / "server.cnf")],
              {"LD_LIBRARY_PATH": str(target / "program/lib"), "HOME": str(target)})


def already_running(runtime, server):
    # A TCP shutdown acknowledgement may precede PID removal by several
    # seconds. Never race a second process against the active data directory.
    deadline = time.monotonic() + 60
    while running_process(runtime / "server.pid", server):
        state = invoke([command(runtime, "mysqladmin"), "--defaults-file=" + str(runtime / "client.cnf"),
                        "--connect-timeout=2", "ping"], "无法核对数据库进程", sql_env(runtime), accepted=(0, 1))
        if state.returncode == 0:
            return True
        require(time.monotonic() < deadline, "原数据库进程仍在运行但尚未就绪，请核对 server.log")
        time.sleep(.25)
    return False


def start(runtime):
    owned(runtime / "data", directory=True)
    owned(runtime / "client.cnf")
    owned(runtime / "server.cnf")
    verify_server(runtime)
    server = command(runtime, SERVER)
    if not already_running(runtime, server):
        available(PORT)
        invoke([server, "--defaults-file=" + str(runtime / "server.cnf"), "--daemonize"],
               "数据库启动失败，请查看实例目录内的 server.log", sql_env(runtime), timeout=180)
    sql_ready(runtime)
    print(ENGINE, VERSION, "at", runtime)


install(ROOT, dict(engine=ENGINE, version=VERSION, port=PORT, user=USER), initialize, start)
