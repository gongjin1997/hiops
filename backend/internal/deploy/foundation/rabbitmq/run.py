# The private port mapper has the same lifetime as this single broker.
import json
import signal
import subprocess
import sys
import time
from pathlib import Path

root = Path(__file__).resolve().parent
config = json.loads((root / "launch.json").read_text(encoding="utf-8"))
env = config["environment"]
host = "127.0.0.1"
epmd_port = env["ERL_EPMD_PORT"]
children = []


def shutdown(sig, frame):
    raise SystemExit(0)


def start(args):
    process = subprocess.Popen(args, stdin=subprocess.DEVNULL, env=env, cwd=root)
    children.append(process)
    return process


signal.signal(signal.SIGTERM, shutdown)
signal.signal(signal.SIGINT, shutdown)
try:
    mapper = start([Path(env["BINDIR"]) / "epmd", "-address", host, "-port", epmd_port])
    for _ in range(100):
        if mapper.poll() is not None:
            sys.exit("EPMD 启动失败，请核对端口")
        ready = subprocess.run([Path(env["BINDIR"]) / "epmd", "-port", epmd_port, "-names"],
                               env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=2)
        if not ready.returncode:
            break
        time.sleep(.05)
    else:
        sys.exit("等待本机 EPMD 超时")
    broker = start([config["broker"]])
    while broker.poll() is None and mapper.poll() is None:
        time.sleep(.5)
    sys.exit(broker.returncode if mapper.poll() is None else 1)
finally:
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    for child in reversed(children):
        if child.poll() is None:
            child.terminate()
            try:
                child.wait(timeout=120)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait()
