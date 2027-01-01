"""Round-trip a confirmed message across restart in a disposable test instance."""
from pathlib import Path
import json
import os
import signal
import socket
import subprocess
import sys
import time

root = Path(sys.argv[1])
port = int(sys.argv[2])
action = sys.argv[3]
if action == "stop" and not (root / "launch.json").exists():
    sys.exit(0)
env = json.loads((root / "launch.json").read_text())["environment"]
pidfile = root / "rabbit.pid"
address = ("127.0.0.1", port)


def listening(number):
    with socket.socket() as sock:
        return sock.connect_ex(("127.0.0.1", int(number))) == 0


def wait(cond):
    for _ in range(300):
        if cond():
            return
        time.sleep(.2)
    sys.exit("timeout waiting for local RabbitMQ")


def stop():
    if pidfile.is_file():
        pid = int(pidfile.read_text())
        if Path("/proc", str(pid), "exe").resolve() == Path(env["BINDIR"], "beam.smp"):
            os.kill(pid, signal.SIGTERM)
    wait(lambda: not any(listening(p) for p in (port, env["ERL_EPMD_PORT"], env["RABBITMQ_DIST_PORT"])))


def message():
    sys.path.insert(0, str(root / "program/client"))
    import pika

    config = dict(x.split(" = ", 1) for x in (root / "rabbitmq.conf").read_text().splitlines())
    login = pika.PlainCredentials("hiops", config["default_pass"])
    with pika.BlockingConnection(pika.ConnectionParameters(*address, credentials=login)) as connection:
        channel = connection.channel()
        name = "test.hiops.delivery"
        if action == "restart":
            channel.queue_declare(name, durable=True)
            channel.confirm_delivery()
            channel.basic_publish("", name, b"42", properties=pika.BasicProperties(delivery_mode=2), mandatory=True)
        else:
            frame, _, body = channel.basic_get(name, auto_ack=False)
            if body != b"42":
                sys.exit("durable message missing")
            if action == "receive":
                channel.basic_ack(frame.delivery_tag)
                channel.queue_delete(name)
            else:
                channel.basic_nack(frame.delivery_tag, requeue=True)


if action == "stop":
    stop()
else:
    message()
    if action == "restart":
        stop()
        with (root / "log/startup.log").open("ab") as log:
            subprocess.Popen([sys.executable, "-I", root / "run.py"], stdin=subprocess.DEVNULL,
                             stdout=log, stderr=log, cwd=root, start_new_session=True)
        wait(lambda: listening(port))
