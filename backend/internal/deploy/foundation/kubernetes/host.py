import socket


UNITS = Path("/etc/systemd/system")
SYSCTL = Path("/etc/sysctl.d/90-hiops-kubernetes.conf")
MODULES = Path("/etc/modules-load.d/hiops-kubernetes.conf")
CNI = Path("/etc/cni/net.d/10-hiops.conflist")
CRI = Path("/etc/containerd/config.toml")


def network(value, name):
    try:
        net = ipaddress.IPv4Network(value)
    except ValueError:
        sys.exit(name + " 请填写完整的 IPv4 网段")
    require(not (net.is_multicast or net.is_loopback or net.is_link_local or net.is_reserved or net.is_unspecified)
            and net.prefixlen >= 12, name + " 不能使用保留网段或过大的地址范围")
    return net


def validate_network(host, pods, services, routes):
    require(pods.prefixlen <= 24 and services.prefixlen <= 28 and not pods.overlaps(services)
            and all(ipaddress.ip_address(host) not in net for net in (pods, services)),
            "Pod 和服务网段须互不重叠，不含节点地址，分别至少能分配 /24 和 /28")
    for route in routes:
        dest = route.get("dst", "default")
        if dest == "default":
            continue
        subnet = ipaddress.IPv4Network(dest, strict=False)
        require(not any(net.overlaps(subnet) for net in (pods, services)), f"集群网段与已有路由 {dest} 重叠")


def fresh_host(host, pods, services, port):
    validate_network(host, pods, services, json.loads(call(["ip", "-j", "-4", "route"], "无法检查路由")))
    for path in (ADMIN.parent, CRI.parent, CNI.parent, SYSCTL, MODULES, Path("/run/containerd"),
                 Path("/var/lib/kubelet"), Path("/var/lib/etcd"), Path("/var/lib/containerd"), Path("/var/lib/cni")):
        require(not os.path.lexists(path), f"已有系统配置或数据 {path}，请先核实或接入已有服务")
    for service in ("docker", "containerd", "kubelet", "k3s", "rke2-server"):
        state = call(["systemctl", "show", "-p", "LoadState", "--value", service + ".service"], "无法检查已有服务")
        require(state.strip() == b"not-found", f"已有 {service} 服务，保留原安装")
    reserved = (2379, 2380, 10248, 10249, 10250, 10256, 10257, 10259)
    require(port not in reserved, "API 端口与组件端口冲突")
    for port in (*reserved, port):
        with socket.socket() as sock:
            try:
                sock.bind(("", port))
            except OSError:
                sys.exit(f"安装所需端口 {port} 已被占用")
    for path, gib in (("/opt", 2), ("/var/lib", 2)):
        require(shutil.disk_usage(path if Path(path).exists() else "/").free >= gib * 1024**3, f"{path} 可用磁盘不足，请预留运行空间")


def preflight(host):
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(platform.machine())
    require(platform.system() == "Linux" and arch and Path("/run/systemd/system").is_dir(),
            "需要使用 systemd 的 Linux amd64 或 arm64 节点")
    require(tuple(map(int, platform.release().split(".")[:2])) >= (5, 10) and
            Path("/sys/fs/cgroup/cgroup.controllers").exists(), "需要内核 5.10 及以上和 cgroup v2")
    require(len(Path("/proc/swaps").read_text().splitlines()) <= 1, "请先在专用节点关闭交换空间并确认重启后仍生效")
    require((os.cpu_count() or 0) >= 2 and int(Path("/proc/meminfo").read_text().split()[1]) >= 1700 * 1024,
            "控制面节点至少需要 2 个逻辑处理器和 2 GiB 内存")
    tools = "systemctl modprobe sysctl ip iptables iptables-restore mount nsenter conntrack socat tc".split()
    missing = [tool for tool in tools if not shutil.which(tool, path=PATH)]
    require(not missing, "请准备系统命令 " + "、".join(missing))
    interfaces = json.loads(call(["ip", "-j", "-4", "addr", "show", "up"], "无法检查本机网卡"))
    require(any(row.get("local") == host for item in interfaces for row in item["addr_info"]),
            "API 地址不在已启用的本机网卡上")
    for module in ("overlay", "br_netfilter"):
        call(["modprobe", "-n", module], "内核不能加载 " + module)
    return arch


def prepare_network():
    write_once(MODULES, "overlay\nbr_netfilter\n", 0o644)
    for module in ("overlay", "br_netfilter"):
        call(["modprobe", module], "无法加载 " + module)
    write_once(SYSCTL, "net.bridge.bridge-nf-call-iptables = 1\nnet.ipv4.ip_forward = 1\n", 0o644)
    call(["sysctl", "-p", str(SYSCTL)], "无法启用容器网络转发")
