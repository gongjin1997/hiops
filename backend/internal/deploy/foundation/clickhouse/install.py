import secrets
import time

BINARY = PurePosixPath(f"clickhouse-common-static-{VERSION}/usr/bin/clickhouse")


def verify_tool(runtime):
    tool = command(runtime, "clickhouse")
    result = invoke([tool, "server", "--version"], "ClickHouse 不能运行，请检查架构和处理器指令集",
                    click_env(runtime), timeout=60)
    require(VERSION.encode("ascii") in result.stdout.split(), "请使用 ClickHouse " + VERSION + " 的 common-static 包")
    return tool


def initialize(stage, target, settings):
    (stage / "bindir").write_text(str(BINARY.parent), encoding="ascii")
    verify_tool(stage)
    (stage / "data").mkdir(mode=0o700)
    password = secrets.token_urlsafe(36)
    digest = hashlib.sha256(password.encode("ascii")).hexdigest()
    (stage / "users.xml").write_text(f"""<clickhouse>
  <profiles><default/></profiles>
  <users><{USER}>
    <password_sha256_hex>{digest}</password_sha256_hex>
    <networks><ip>{HOST}</ip></networks>
    <profile>default</profile><quota>default</quota>
    <access_management>1</access_management>
  </{USER}></users>
  <quotas><default/></quotas>
</clickhouse>
""", encoding="utf-8")
    (stage / "client.xml").write_text(f"""<clickhouse>
  <host>{HOST}</host><port>{PORT}</port>
  <user>{USER}</user><password>{password}</password>
</clickhouse>
""", encoding="utf-8")
    (stage / "config.xml").write_text(f"""<clickhouse>
  <logger><level>warning</level><console>true</console></logger>
  <path>{target}/data/</path>
  <access_control_path>{target}/data/access/</access_control_path>
  <listen_host>{HOST}</listen_host><tcp_port>{PORT}</tcp_port>
  <users_config>{target}/users.xml</users_config>
  <background_schedule_pool_size>4</background_schedule_pool_size>
  <background_message_broker_schedule_pool_size>4</background_message_broker_schedule_pool_size>
  <background_distributed_schedule_pool_size>4</background_distributed_schedule_pool_size>
  <background_buffer_flush_schedule_pool_size>4</background_buffer_flush_schedule_pool_size>
  <mlock_executable>false</mlock_executable>
</clickhouse>
""", encoding="utf-8")
    user_unit(stage, settings, arguments(target, target / "program" / BINARY), click_env(target))


def arguments(runtime, tool):
    return [tool, "server", "--config-file=" + str(runtime / "config.xml"),
            "--pid-file=" + str(runtime / "server.pid")]


def start(runtime):
    for name in ("client.xml", "config.xml", "users.xml"):
        owned(runtime / name)
    owned(runtime / "data", directory=True)
    tool = verify_tool(runtime)
    if not running_process(runtime / "server.pid", tool):
        available(PORT)
        with (runtime / "server.log").open("ab") as log:
            process = subprocess.Popen(arguments(runtime, tool), cwd=runtime, env=click_env(runtime),
                                       stdin=subprocess.DEVNULL, stdout=log, stderr=log, start_new_session=True)
        for _ in range(360):
            require(process.poll() is None, "ClickHouse 启动失败，请查看实例内的 server.log")
            try:
                with socket.create_connection((HOST, PORT), timeout=1):
                    break
            except OSError:
                time.sleep(.25)
        else:
            sys.exit("等待 ClickHouse 就绪超时，请查看实例内的 server.log")
    click_ready(runtime)
    print("ClickHouse", VERSION, "at", runtime)


install(ROOT, dict(engine=ENGINE, version=VERSION, port=PORT, user=USER), initialize, start, member=BINARY)
