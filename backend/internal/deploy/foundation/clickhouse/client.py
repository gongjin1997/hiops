USER = os.environ["CLICKHOUSE_USER"]


def click_env(runtime):
    env = service_env(runtime)
    if runtime is not None:
        env.update(HOME=str(runtime), CLICKHOUSE_WATCHDOG_ENABLE="0")
    return env


def click_ready(runtime):
    config = runtime / "client.xml" if runtime is not None else HOME / f".config/hiops/clickhouse-{PORT}.xml"
    require(config.is_file(), "请准备检查账号的 ClickHouse 客户端配置")
    owned(config)
    if runtime is None:
        client = shutil.which("clickhouse-client")
        args = [client] if client else [command(None, "clickhouse"), "client"]
    else:
        args = [command(runtime, "clickhouse"), "client"]
    result = invoke(args + ["--config-file=" + str(config), "--host", HOST, "--port", PORT,
                            "--user", USER, "--connect_timeout=5", "--receive_timeout=10",
                            "--query", "SELECT 1, version() FORMAT TabSeparated"],
                    "ClickHouse 登录或查询失败，请检查客户端配置和原生 TCP 端口", click_env(runtime))
    row = result.stdout.decode("ascii", "replace").strip().split("\t")
    require(len(row) == 2 and row[0] == "1" and row[1].split(".")[:2] == VERSION.split(".")[:2],
            "ClickHouse 服务版本与方案不匹配")
    print("ClickHouse", row[1], "SELECT 1 OK on", PORT)
