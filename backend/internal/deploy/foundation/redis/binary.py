import secrets


def verify_server(runtime):
    result = invoke([command(runtime, "redis-server"), "--version"],
                    "redis-server 不可执行，请核对架构和运行库", service_env(runtime))
    require(("v=" + VERSION).encode("ascii") in result.stdout.split(), "离线包需包含 Redis " + VERSION)


def initialize(stage, target, settings):
    prefix = stage / "program"
    bindir = program(prefix, "redis-server").parent
    (stage / "bindir").write_text(str(bindir.relative_to(prefix)), encoding="utf-8")
    verify_server(stage)
    (stage / "data").mkdir(mode=0o700)
    (stage / "redis.auth").write_text("requirepass " + secrets.token_urlsafe(36) + "\n", encoding="ascii")
    with (stage / "redis.conf").open("x", encoding="utf-8") as config:
        print(f"""bind 127.0.0.1
protected-mode yes
port {PORT}
dir {target}/data
pidfile {target}/redis.pid
logfile {target}/redis.log
include {target}/redis.auth
databases 128
appendonly yes
appendfsync everysec
daemonize no""", file=config)
    binary = target / command(stage, "redis-server").relative_to(stage)
    user_unit(stage, settings, [binary, target / "redis.conf"],
              {"LD_LIBRARY_PATH": str(target / "program" / "lib")})


def start(runtime):
    verify_server(runtime)
    owned(runtime / "data", directory=True)
    owned(runtime / "redis.conf")
    owned(runtime / "redis.auth")
    with socket.socket() as sock:
        running = sock.connect_ex((HOST, PORT)) == 0
    if not running:
        available(PORT)
        invoke([command(runtime, "redis-server"), runtime / "redis.conf", "--daemonize", "yes"],
               "Redis 启动失败，请核对 redis.log", service_env(runtime))
    verify_redis(runtime)
    print("Redis", VERSION, "at", runtime)


install(ROOT, dict(engine=ENGINE, version=VERSION, port=PORT), initialize, start)
