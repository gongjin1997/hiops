import ipaddress
import json
import os
from pathlib import Path
import subprocess
import sys


ROOT = Path("/opt/hiops/kubernetes")
BIN = ROOT / "bin"
ADMIN = Path("/etc/kubernetes/admin.conf")
PATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
PREFIX = "hiops.local/kubernetes/"
VERSION = "1.37.4"


def require(condition, message):
    if not condition:
        sys.exit(message)


def address(value):
    try:
        ip = ipaddress.IPv4Address(value)
    except ValueError:
        sys.exit("请填写本机固定的 IPv4 地址")
    require(not (ip.is_loopback or ip.is_multicast or ip.is_link_local or ip.is_reserved or ip.is_unspecified)
            and str(ip) == value, "请使用集群内其他节点能访问的本机 IPv4 地址")
    return value


def context():
    require(os.geteuid() == 0 and sys.version_info >= (3, 9), "需要 root 执行账号和 Python 3.9 及以上")
    os.umask(0o077)
    return address(os.environ["KUBE_HOST"]), int(os.environ["KUBE_PORT"])


def call(args, reason, timeout=45, log=None, soft=False):
    env = {"PATH": str(BIN) + ":" + PATH, "HOME": "/root", "LC_ALL": "C"}
    try:
        result = subprocess.run(args, cwd="/", env=env, timeout=timeout, stdin=subprocess.DEVNULL,
                                stdout=log or subprocess.PIPE, stderr=subprocess.STDOUT if log else subprocess.DEVNULL)
        if result.returncode == 0:
            return result.stdout or b""
    except (OSError, subprocess.TimeoutExpired):
        pass
    if not soft:
        sys.exit(reason)


def kubectl(*args, soft=False):
    return call(["kubectl", "--kubeconfig", str(ADMIN), "--request-timeout=15s", *args],
                "无法查询集群，请核对 kubectl、节点管理配置和 API 服务", timeout=25, soft=soft)


def control_ready(nodes, host):
    for node in nodes:
        status = node["status"]
        if not any(ip["type"] == "InternalIP" and ip["address"] == host for ip in status.get("addresses", [])):
            continue
        return ("node-role.kubernetes.io/control-plane" in node["metadata"].get("labels", {})
                and any(c["type"] == "Ready" and c["status"] == "True" for c in status.get("conditions", [])))
    return False


def api(path):
    data = kubectl("get", "--raw=" + path, soft=True)
    return json.loads(data) if data else {}


def replicas_ready(row):
    status = row.get("status", {})
    if status.get("observedGeneration", 0) < row.get("metadata", {}).get("generation", 1):
        return False
    if row.get("kind") == "DaemonSet":
        desired, ready = status.get("desiredNumberScheduled"), status.get("numberReady", 0)
    else:
        desired, ready = row.get("spec", {}).get("replicas"), status.get("readyReplicas", 0)
    return bool(desired) and ready >= desired


def check_endpoint(host, port):
    require(ADMIN.is_file() and ADMIN.resolve() == ADMIN and ADMIN.stat().st_uid == 0
            and ADMIN.stat().st_mode & 0o077 == 0, "请在控制面节点准备仅 root 可读的 /etc/kubernetes/admin.conf")
    target = kubectl("config", "view", "--minify", "-o", "jsonpath={.clusters[0].cluster.server}").decode()
    require(target == f"https://{host}:{port}", "API 地址与本机管理配置不一致")


def api_issue():
    if (kubectl("get", "--raw=/readyz", soft=True) or b"").strip() != b"ok":
        return "API 服务尚未就绪，请检查 kubelet、etcd 和控制面日志"


def cluster_issue(host):
    problem = api_issue()
    if problem:
        return problem
    version = api("/version")
    if not version:
        return "无法读取 Kubernetes 版本"
    require(version["gitVersion"].startswith("v1.37."), "API 服务须为 Kubernetes 1.37")
    if not control_ready(api("/api/v1/nodes").get("items", []), host):
        return "控制面节点尚未就绪，请检查节点地址、容器运行时和网络"
    for resource, name in (("deployments/coredns", "CoreDNS"), ("daemonsets/kube-proxy", "kube-proxy")):
        if not replicas_ready(api("/apis/apps/v1/namespaces/kube-system/" + resource)):
            return f"{name} 尚未就绪，请检查 kube-system 中的 Pod 和事件"
