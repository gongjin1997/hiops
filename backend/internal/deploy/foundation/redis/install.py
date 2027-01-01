"""Redis configuration adapted from open-hand/middleware, roles/redis.
@REDIS_LICENSE@
"""
# Redis single-host profile. Only start a new instance or the same managed container.
import json
import os
import socket
import subprocess
import sys

IMAGE = "redis@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe"
CONFIG = """@REDIS_CONFIG@"""
port = os.environ["REDIS_PORT"]
if not (port.isdecimal() and str(int(port)) == port and 1024 <= int(port) <= 65535):
    sys.exit("Redis port must be an integer between 1024 and 65535")
name = "hiops-redis-" + port
label = "io.hiops.redis"
owner = os.environ["INSTANCE_ID"]
paths = ("/usr/bin/docker", "/usr/local/bin/docker")
binary = next((p for p in paths if os.access(p, os.X_OK)), None)
if not binary:
    sys.exit("Docker CLI required on this node")


def docker(*args, timeout=30):
    try:
        result = subprocess.run([binary, "--host", "unix:///var/run/docker.sock", *args],
                                timeout=timeout, text=True, capture_output=True)
    except subprocess.TimeoutExpired:
        sys.exit("Docker " + args[0] + " timed out. Check the local engine and network before retrying.")
    if result.returncode:
        sys.exit("Docker " + args[0] + " failed. Check the local engine, image, account and port.")
    return result.stdout.strip()


def resource(kind):
    names = docker(kind, "ls", *(["-a"] if kind == "container" else []),
                   "--format", "{{.Names}}" if kind == "container" else "{{.Name}}")
    if name not in names.splitlines():
        return None
    obj = json.loads(docker(kind, "inspect", name))[0]
    labels = (obj["Config"] if kind == "container" else obj).get("Labels") or {}
    if labels.get(label) != owner:
        sys.exit("Existing " + kind + " belongs to another instance. Check the host and use an unused port.")
    return obj


command = ["redis-server"]
for line in CONFIG.splitlines():
    if line.strip() and not line.startswith("#"):
        key, value = line.split(None, 1)
        command.extend(["--" + key, value])

container = resource("container")
if container is None:
    # Fail before creating anything when another application already owns this endpoint.
    with socket.socket() as probe:
        try:
            probe.bind(("127.0.0.1", int(port)))
        except OSError:
            sys.exit("Local port unavailable. Use another port or connect to the existing service.")
    if IMAGE.split("@")[1] not in docker("image", "ls", "--digests", "--format", "{{.Digest}}", "redis").splitlines():
        docker("pull", IMAGE, timeout=900)
    tag = label + "=" + owner
    if resource("network") is None:
        docker("network", "create", "--label", tag, "--opt", "com.docker.network.bridge.enable_icc=false", name)
    if resource("volume") is None:
        docker("volume", "create", "--label", tag, name)
    docker("run", "-d", "--pull=never", "--name", name, "--label", tag,
           "--network", name, "--publish", "127.0.0.1:" + port + ":6379/tcp",
           "--restart", "unless-stopped", "--mount", "type=volume,src=" + name + ",dst=/data",
           IMAGE, *command, timeout=90)
else:
    ports = container["HostConfig"]["PortBindings"] or {}
    if (container["Config"]["Image"] != IMAGE or container["HostConfig"]["NetworkMode"] != name
            or container["Config"]["Cmd"] != command
            or ports != {"6379/tcp": [{"HostIp": "127.0.0.1", "HostPort": port}]}
            or not any(m.get("Name") == name and m.get("Destination") == "/data" for m in container["Mounts"])
            or resource("volume") is None or resource("network") is None):
        sys.exit("Existing container differs, manual confirmation required")
    if not container["State"]["Running"]:
        docker("start", container["Id"])
print(name + " started; verify the local Redis endpoint next")
