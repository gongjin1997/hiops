import secrets

LAUNCHER = @LAUNCHER@


def internal_ports():
    with socket.socket() as mapper, socket.socket() as distribution:
        result = []
        for sock, preferred in [(mapper, 4369), (distribution, PORT + 20000)]:
            try:
                if preferred in (PORT, *result) or preferred > 65535:
                    raise OSError()
                sock.bind((HOST, preferred))
            except OSError:
                sock.bind((HOST, 0))
            result.append(sock.getsockname()[1])
        require(PORT not in result, "无法分配独立的本机端口，请重试")
        return result


def initialize(stage, target, settings):
    program_dir = stage / "program"
    rabbit = program_dir / ("rabbitmq_server-" + VERSION)
    server = rabbit / "sbin" / "rabbitmq-server"
    app = rabbit / "plugins" / ("rabbit-" + VERSION) / "ebin" / "rabbit.app"
    require(os.access(server, os.X_OK) and app.is_file() and
            ('{vsn, "' + VERSION + '"}') in app.read_text("utf-8"), "请核对 RabbitMQ " + VERSION + " 通用包")
    amqp_client(stage)
    otp = program_dir / "erlang"
    erlexec = program(otp, "erlexec")
    version = otp / "releases" / "27" / "OTP_VERSION"
    require(version.is_file() and version.read_text().startswith("27."), "请使用配套的 Erlang OTP 27 程序目录")
    for directory in ("bin", "home", "data", "log"):
        (stage / directory).mkdir(mode=0o700)
    # Distribution-specific erl wrappers can hard-code /usr/lib/erlang.
    # erlexec uses the selected, relocatable ROOTDIR and BINDIR instead.
    os.link(erlexec, stage / "bin" / "erl")
    env = service_env(stage)
    env.update(ROOTDIR=str(otp), BINDIR=str(erlexec.parent), EMU="beam", PROGNAME="erl")
    release = invoke([erlexec, "+S", "1:1", "-noshell", "-eval",
                      'io:format("~s",[erlang:system_info(otp_release)]),halt().'],
                     "Erlang 运行时不可执行，请核对架构和依赖", env)
    require(release.stdout == b"27", "Erlang OTP 版本不符")
    epmd, distribution = internal_ports()
    with (stage / "rabbitmq.conf").open("x", encoding="utf-8") as config:
        print(f"listeners.tcp.local = {HOST}:{PORT}", f"default_user = {USER}",
              "default_pass = " + secrets.token_urlsafe(36),
              "distribution.listener.interface = 127.0.0.1", sep="\n", file=config)
    erts = target / erlexec.parent.relative_to(stage)
    env = dict(HOME=str(target / "home"), PATH=f"{target}/bin:{erts}:/usr/bin:/bin",
               ROOTDIR=str(target / "program/erlang"), BINDIR=str(erts), EMU="beam", PROGNAME="erl",
               LANG="C.UTF-8", LD_LIBRARY_PATH=str(target / "program/lib"),
               ERL_EPMD_ADDRESS=HOST, ERL_EPMD_PORT=str(epmd), RABBITMQ_DIST_PORT=str(distribution),
               ERL_CRASH_DUMP=str(target / "log/erl.dump"), RABBITMQ_LOG_BASE=str(target / "log"),
               RABBITMQ_NODENAME=f"hiops{PORT}@localhost", RABBITMQ_MNESIA_BASE=str(target / "data"),
               RABBITMQ_PID_FILE=str(target / "rabbit.pid"), RABBITMQ_CONFIG_FILE=str(target / "rabbitmq.conf"),
               RUNNING_UNDER_SYSTEMD="true",
               RABBITMQ_SERVER_ADDITIONAL_ERL_ARGS="+S 2:2 +A 4 -kernel inet_dist_use_interface {127,0,0,1}")
    (stage / "launch.json").write_text(json.dumps(dict(environment=env,
        broker=str(target / server.relative_to(stage)))), encoding="utf-8")
    (stage / "run.py").write_text(LAUNCHER, encoding="utf-8")
    user_unit(stage, settings, [sys.executable, "-I", target / "run.py"], {})


def start(runtime):
    for file in ("launch.json", "rabbitmq.conf", "run.py"):
        owned(runtime / file)
    env = json.loads((runtime / "launch.json").read_text("utf-8"))["environment"]
    process = None
    pid = runtime / "rabbit.pid"
    running = False
    if pid.is_file() and not pid.is_symlink():
        try:
            running = Path("/proc", str(int(pid.read_text())), "exe").resolve(strict=True) == Path(env["BINDIR"], "beam.smp")
        except FileNotFoundError:
            pass
    if not running:
        for port in (PORT, int(env["ERL_EPMD_PORT"]), int(env["RABBITMQ_DIST_PORT"])):
            available(port)
        with (runtime / "log/startup.log").open("ab") as log:
            process = subprocess.Popen([sys.executable, "-I", runtime / "run.py"], cwd=runtime,
                                       env=service_env(runtime), stdin=subprocess.DEVNULL,
                                       stdout=log, stderr=log, start_new_session=True)
    amqp_ready(runtime, process)
    print("RabbitMQ at", runtime, "EPMD", env["ERL_EPMD_PORT"], "distribution", env["RABBITMQ_DIST_PORT"])


install(ROOT, dict(engine=ENGINE, version=VERSION, port=PORT, user=USER), initialize, start)
