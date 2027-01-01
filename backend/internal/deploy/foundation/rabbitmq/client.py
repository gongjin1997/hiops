import logging
import time

USER = os.environ["RABBITMQ_USER"]


def amqp_client(runtime):
    sys.dont_write_bytecode = True
    if runtime is not None:
        client = runtime / "program" / "client"
        require((client / "pika" / "__init__.py").is_file(), "离线包缺少 client/pika")
        sys.path.insert(0, str(client))
    try:
        import pika
    except ImportError:
        sys.exit("请在执行账号的 Python 3 环境提供 Pika 客户端")
    require(pika.__version__ == "1.3.2", "就绪检查需要 Pika 1.3.2")
    logging.getLogger("pika").addHandler(logging.NullHandler())
    return pika


def amqp_ready(runtime, starting=None):
    pika = amqp_client(runtime)
    if runtime is None:
        path = HOME / ".config" / "hiops" / f"rabbitmq-{PORT}.password"
        require(path.is_file(), "请准备本机检查账号的 RabbitMQ 连接凭据")
        owned(path)
        password = path.read_text("utf-8").rstrip("\r\n")
    else:
        path = runtime / "rabbitmq.conf"
        owned(path)
        settings = dict(line.split(" = ", 1) for line in path.read_text("utf-8").splitlines())
        password = settings.get("default_pass")
    require(password, "RabbitMQ 连接凭据不能为空")
    params = pika.ConnectionParameters(host=HOST, port=PORT, virtual_host="/",
                                       credentials=pika.PlainCredentials(USER, password),
                                       socket_timeout=4, stack_timeout=8,
                                       blocked_connection_timeout=5, heartbeat=10)
    deadline = time.monotonic() + 90
    while True:
        if starting is not None:
            require(starting.poll() is None, "RabbitMQ 启动失败，请查看实例目录内的 log/startup.log")
        try:
            client = pika.BlockingConnection(params)
            break
        except (pika.exceptions.ProbableAuthenticationError, pika.exceptions.ProbableAccessDeniedError):
            sys.exit("登录 RabbitMQ 失败，请核对账号以及 / 虚拟主机的访问权限")
        except (OSError, pika.exceptions.AMQPError):
            if starting is None or time.monotonic() > deadline:
                sys.exit("AMQP 连接失败，请核对端口和服务日志")
            time.sleep(.5)
    try:
        with client as connection:
            properties = connection._impl.server_properties
            version = properties.get("version", "")
            require(properties.get("product") == "RabbitMQ" and
                    version.split(".")[:2] == VERSION.split(".")[:2],
                    "需要 RabbitMQ " + ".".join(VERSION.split(".")[:2]) + " 服务")
            connection.channel().close()
    except (OSError, pika.exceptions.AMQPError):
        sys.exit("无法打开 AMQP 通道，请核对服务状态")
    print("RabbitMQ", version, "authenticated AMQP channel ready on", PORT)
