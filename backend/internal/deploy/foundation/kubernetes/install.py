def install():
    host, port = context()
    pods = network(os.environ["POD_CIDR"], "Pod 网段")
    services_net = network(os.environ["SERVICE_CIDR"], "服务网段")
    instance = os.environ["INSTANCE_ID"]
    package = media(instance)
    settings = {"instance": instance, "host": host, "port": port, "media": package.parent.name,
                "pods": str(pods), "services": str(services_net)}
    arch = preflight(host)
    with Path("/run/hiops-kubernetes.lock").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            sys.exit("本机有 Kubernetes 安装正在运行")
        if not os.path.lexists(ROOT):
            fresh_host(host, pods, services_net, port)
        manifest = claim(settings, package, arch)
        prepare_network()
        services()
        ensure_images(manifest)
        initialize(host, port, platform.node().lower(), pods, services_net)
        print("Kubernetes 已就绪，管理配置保留在控制面节点")


install()
