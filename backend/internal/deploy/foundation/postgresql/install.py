import secrets


def verify_tools(runtime):
    env = pg_env(runtime)
    for name in ("postgres", "pg_ctl", "initdb", "pg_isready", "psql"):
        result = invoke([pg_command(runtime, name), "--version"], name + " 不可运行，请核对架构和系统依赖", env)
        words = result.stdout.decode("ascii", "replace").split()
        require(len(words) >= 3 and words[0] == name and words[1] == "(PostgreSQL)" and words[2] == VERSION,
                "工具链版本不符，需要 PostgreSQL " + VERSION)


def initialize(runtime, target, settings):
    prefix = runtime / "program"
    bindir = program(prefix, "postgres").parent
    (runtime / "bindir").write_text(str(bindir.relative_to(prefix)), encoding="utf-8")
    verify_tools(runtime)
    password = secrets.token_urlsafe(36)
    with (runtime / "pgpass").open("x", encoding="ascii") as f:
        f.write(f"{HOST}:{PORT}:postgres:{USER}:{password}\n")
    temporary = runtime / "init.pw"
    try:
        with temporary.open("x", encoding="ascii") as f:
            f.write(password + "\n")
        invoke([pg_command(runtime, "initdb"), "-D", runtime / "data", "--encoding=UTF8",
                "--locale=C", "--username", USER, "--pwfile", temporary,
                "--auth-local=scram-sha-256", "--auth-host=scram-sha-256"],
               "初始化失败，请核对磁盘空间、运行库和安装包的目录布局", pg_env(runtime), timeout=300)
    finally:
        temporary.unlink(missing_ok=True)
    server = pg_command(runtime, "postgres").relative_to(runtime)
    user_unit(runtime, settings, [target / server, "-D", target / "data"],
              {"LD_LIBRARY_PATH": str(target / "program" / "lib")}, signal="SIGINT")
    with (runtime / "data" / "postgresql.conf").open("a", encoding="utf-8") as config:
        config.write("\nlisten_addresses = '127.0.0.1'\nunix_socket_directories = ''\n")
        config.write("port = " + str(PORT) + "\npassword_encryption = 'scram-sha-256'\n")


def start(runtime):
    owned(runtime / "pgpass")
    owned(runtime / "data", directory=True)
    require((runtime / "data" / "PG_VERSION").read_text().strip() == VERSION.split(".")[0],
            "已有数据主版本不一致，停止启动")
    verify_tools(runtime)
    ctl = [pg_command(runtime, "pg_ctl"), "-D", runtime / "data"]
    env = pg_env(runtime)
    state = invoke(ctl + ["status"], "无法检查原 PostgreSQL 数据目录", env, accepted=(0, 3))
    if state.returncode == 3:
        available(PORT)
        invoke(ctl + ["-w", "-t", "90", "-l", runtime / "postgres.log", "start"],
               "PostgreSQL 启动失败，请查看实例目录内的 postgres.log", env, timeout=100)
    print("PostgreSQL", VERSION, "local port", PORT, "at", runtime)


install(ROOT, dict(engine="postgresql", version=VERSION, port=PORT, user=USER), initialize, start)
