import secrets
import time


def server_path(base):
    binary = base / "bin" / SERVER
    return binary if binary.is_file() else base / "sbin" / SERVER


def layout(base):
    share = next((p for p in (base / "share", base / "share/mariadb", base / "share/mysql")
                  if (p / "english/errmsg.sys").is_file()), None)
    plugins = next((p for p in (base / "lib/plugin", base / "lib/mysql/plugin") if p.is_dir()), None)
    require(share and plugins, "请保留数据库的 share 和插件目录")
    return share.relative_to(base), plugins.relative_to(base)


def verify_server(runtime):
    server = server_path(runtime / "program" / ENGINE)
    for path in (server, command(runtime, CLIENT), command(runtime, ADMIN)):
        result = invoke([path, "--no-defaults", "--version"],
                        path.name + " 不可执行，请核对架构与运行库", sql_env(runtime))
        text = result.stdout.decode("ascii", "replace")
        version = re.search(r"\b(?:Ver|from)\s+([\d.]+)", text)
        require(version and version.group(1) == VERSION and ("MariaDB" in text) == MARIA,
                "工具版本不符，需要 " + ENGINE + " " + VERSION)


def bootstrap(stage, password, share, plugins):
    base = stage / "program" / ENGINE
    init = stage / "init.sql"
    log = stage / "init.log"
    account = f"'{USER}'@'{HOST}'"
    try:
        with init.open("x", encoding="ascii") as sql:
            if MARIA:
                # Load the grant tables just created by mariadb-install-db
                # before using the normal account management statements.
                print("FLUSH PRIVILEGES;", file=sql)
            print(f"CREATE USER {account} IDENTIFIED BY '{password}';", file=sql)
            print(f"GRANT ALL PRIVILEGES ON *.* TO {account} WITH GRANT OPTION;", file=sql)
            if not MARIA:
                print("ALTER USER 'root'@'localhost' ACCOUNT LOCK;", file=sql)
        common = ["--no-defaults", "--basedir=" + str(base), "--datadir=" + str(stage / "data")]
        if MARIA:
            args = [program(base, "mariadb-install-db"), *common, "--skip-test-db",
                    "--auth-root-authentication-method=socket", "--auth-root-socket-user=root",
                    "--extra-file=" + str(init)]
        else:
            args = [server_path(base), *common, "--initialize", "--skip-log-bin",
                    "--lc-messages-dir=" + str(base / share), "--plugin-dir=" + str(base / plugins),
                    "--init-file=" + str(init), "--log-error=" + str(log),
                    "--secure-file-priv=NULL", "--mysqlx=OFF"]
        invoke([*args, "--character-set-server=utf8mb4"],
               "初始化失败，请核对主机名、安装包、运行库和磁盘空间", sql_env(stage), timeout=300)
    finally:
        init.unlink(missing_ok=True)
        # The server may have logged the temporary root password here.
        log.unlink(missing_ok=True)


def initialize(stage, target, settings):
    (stage / "bindir").write_text(ENGINE + "/bin", encoding="ascii")
    verify_server(stage)
    password = secrets.token_urlsafe(36) + "Az1!"
    source = stage / "program" / ENGINE
    share, plugins = layout(source)
    bootstrap(stage, password, share, plugins)
    (stage / "data").chmod(0o700)
    base = target / "program" / ENGINE
    with (stage / "client.cnf").open("x", encoding="ascii") as config:
        print("[client]", "user=" + USER, "password=" + password,
              "protocol=tcp", "host=" + HOST, "port=" + str(PORT), sep="\n", file=config)
    with (stage / "server.cnf").open("x", encoding="utf-8") as config:
        print(f"""[mysqld]
basedir={base}
datadir={target}/data
lc-messages-dir={base / share}
plugin-dir={base / plugins}
pid-file={target}/server.pid
socket=hiops.sock
log-error={target}/server.log
bind-address={HOST}
port={PORT}
character-set-server=utf8mb4
skip-name-resolve""", file=config)
        if MARIA:
            (stage / "exchange").mkdir(mode=0o700)
            print("secure-file-priv=" + str(target / "exchange"), file=config)
        else:
            print("mysqlx=OFF", "secure-file-priv=NULL", sep="\n", file=config)
    binary = target / server_path(source).relative_to(stage)
    user_unit(stage, settings, [binary, "--defaults-file=" + str(target / "server.cnf")],
              {"LD_LIBRARY_PATH": str(target / "program/lib"), "HOME": str(target)})


def ready(runtime, server, process=None):
    # A TCP shutdown acknowledgement may precede PID removal by several
    # seconds. Never race a second process against the active data directory.
    deadline = time.monotonic() + 60
    while process is not None or running_process(runtime / "server.pid", server):
        if process is not None:
            require(process.poll() is None, "数据库启动失败，请查看实例目录内的 server.log")
        state = invoke([command(runtime, ADMIN), "--defaults-file=" + str(runtime / "client.cnf"),
                        "--connect-timeout=2", "ping"], "无法核对数据库进程", sql_env(runtime), accepted=(0, 1))
        if state.returncode == 0:
            return True
        require(time.monotonic() < deadline, "数据库进程仍在运行但尚未就绪，请核对 server.log")
        time.sleep(.25)
    return False


def start(runtime):
    owned(runtime / "data", directory=True)
    owned(runtime / "client.cnf")
    owned(runtime / "server.cnf")
    verify_server(runtime)
    server = server_path(runtime / "program" / ENGINE)
    if not ready(runtime, server):
        available(PORT)
        with (runtime / "server.log").open("ab") as log:
            process = subprocess.Popen([server, "--defaults-file=" + str(runtime / "server.cnf")],
                                       cwd=runtime, env=sql_env(runtime), stdin=subprocess.DEVNULL,
                                       stdout=log, stderr=log, start_new_session=True)
        ready(runtime, server, process)
    sql_ready(runtime)
    print(ENGINE, VERSION, "at", runtime)


install(ROOT, dict(engine=ENGINE, version=VERSION, port=PORT, user=USER), initialize, start)
