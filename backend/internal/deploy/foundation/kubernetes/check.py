host, port = context()
check_endpoint(host, port)
problem = cluster_issue(host)
if problem:
    sys.exit(problem)
print("API 服务、控制面节点、CoreDNS 和 kube-proxy 就绪")
