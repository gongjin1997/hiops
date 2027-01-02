import time


# On a single controller there is no standby to promote during a short
# CPU or disk stall. Avoid a restart loop while the first pods start.
ELECTION = '''  extraArgs:
    - name: leader-elect-lease-duration
      value: "60s"
    - name: leader-elect-renew-deadline
      value: "40s"
    - name: leader-elect-retry-period
      value: "5s"'''


def configuration(host, port, name, pods, services):
    require(re.fullmatch(r"[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?", name), "节点主机名须为小写 DNS 名称")
    return f"""apiVersion: kubeadm.k8s.io/v1beta4
kind: InitConfiguration
localAPIEndpoint:
  advertiseAddress: "{host}"
  bindPort: {port}
nodeRegistration:
  name: "{name}"
  criSocket: {SOCKET}
  imagePullPolicy: Never
  taints: []
  kubeletExtraArgs:
    - name: node-ip
      value: "{host}"
timeouts:
  kubernetesAPICall: 3m0s
  kubeletHealthCheck: 4m0s
---
apiVersion: kubeadm.k8s.io/v1beta4
kind: ClusterConfiguration
kubernetesVersion: v{VERSION}
controlPlaneEndpoint: "{host}:{port}"
imageRepository: {PREFIX.rstrip("/")}
apiServer:
  extraArgs:
    - name: etcd-healthcheck-timeout
      value: "5s"
    - name: etcd-readycheck-timeout
      value: "5s"
controllerManager:
{ELECTION}
scheduler:
{ELECTION}
networking:
  podSubnet: "{pods}"
  serviceSubnet: "{services}"
---
apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
cgroupDriver: systemd
rotateCertificates: true
"""


def bridge(name, pods):
    end = time.monotonic() + 180
    while time.monotonic() < end:
        result = kubectl("get", "node", name, "-o", "jsonpath={.spec.podCIDR}", soft=True)
        if result:
            cidr = ipaddress.IPv4Network(result.decode())
            require(cidr.subnet_of(pods), "控制面分配的节点地址范围超出声明")
            config = {"cniVersion": "1.0.0", "name": "hiops", "plugins": [
                {"type": "bridge", "bridge": "cni0", "isGateway": True, "ipMasq": True, "hairpinMode": True,
                 "ipam": {"type": "host-local", "subnet": str(cidr), "routes": [{"dst": "0.0.0.0/0"}]}},
                {"type": "portmap", "capabilities": {"portMappings": True}},
            ]}
            write_once(CNI, json.dumps(config, sort_keys=True), 0o644)
            return
        time.sleep(4)
    sys.exit("尚未分配节点 Pod 网段，请检查控制器和 kubelet 日志")


def wait_ready(probe, duration):
    end = time.monotonic() + duration
    previous = None
    while time.monotonic() < end:
        issue = probe()
        if not issue:
            return
        if issue != previous:
            print("等待", issue, flush=True)
            previous = issue
        time.sleep(5)
    sys.exit(previous)


def etcd_issue():
    identity = ADMIN.parent / "pki/etcd"
    response = call(["etcdctl", "--endpoints=https://127.0.0.1:2379", "--command-timeout=15s",
                     "--cacert", str(identity / "ca.crt"), "--cert", str(identity / "healthcheck-client.crt"),
                     "--key", str(identity / "healthcheck-client.key"), "endpoint", "health"],
                    "本机 etcd 未就绪", timeout=30, soft=True)
    if response is None:
        return "本机 etcd 未就绪，请检查静态 Pod、证书和数据目录"


def initialize(host, port, name, pods, services):
    config = ROOT / "init.yaml"
    write_once(config, configuration(host, port, name, pods, services))
    phases = ROOT / "phases"
    phases.mkdir(mode=0o700, exist_ok=True)

    def phase(verb, timeout=180):
        checkpoint = phases / verb.replace(" ", "-")
        if checkpoint.is_file():
            return
        print("kubeadm", verb, flush=True)
        with (ROOT / "kubeadm.log").open("ab") as log:
            call(["kubeadm", "init", "phase", *verb.split(), "--config", str(config)],
                 f"初始化停在 {verb}，请在节点检查 {ROOT}/kubeadm.log", timeout, log)
        write_once(checkpoint, "done\n")

    for verb in ("preflight", "certs all", "kubeconfig all", "etcd local", "kubelet-start"):
        phase(verb)
    # Static etcd runs without a working API or CNI. Delay the other clients
    # until the API has initialized its own storage and default resources.
    wait_ready(etcd_issue, 180)
    phase("control-plane apiserver")
    check_endpoint(host, port)
    wait_ready(api_issue, 360)
    for verb in ("upload-config all", "control-plane controller-manager", "control-plane scheduler",
                 "mark-control-plane", "kubelet-finalize all"):
        phase(verb)
    bridge(name, pods)
    phase("addon all")
    wait_ready(lambda: cluster_issue(host), 480)
