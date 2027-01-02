package foundation

import (
	"maps"
	"net/netip"
	"strings"

	"hiops/internal/ops"
)

const kubeadm = "kubeadm-1.37"

func kubernetesPreset() preset {
	const (
		install = "hiops.kubeadm137.install"
		check   = "hiops.kubeadm137.check"
		octet   = `(?:25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])`
		ipv4    = octet + `(?:\.` + octet + `){3}`
		cidr    = ipv4 + `/(?:1[2-9]|2[0-9])`
	)
	common := script("kubernetes/common.py")
	fields := map[string]string{"KUBE_HOST": ipv4, "KUBE_PORT": servicePort}
	create := maps.Clone(fields)
	create[InstanceParam] = `[a-f0-9]{32}`
	create["HIOPS_ARTIFACT_DIR"] = `/.+`
	create["POD_CIDR"], create["SERVICE_CIDR"] = cidr, cidr
	return preset{
		FoundationPreset: FoundationPreset{Code: kubeadm, Name: "Kubernetes 单控制面", Version: "1.37.4",
			RequiredUser: "root", Outputs: []string{"KUBE_HOST", "KUBE_PORT"},
			Description: "专用 Linux 主机，内核 5.10 及以上，systemd、cgroup v2、Python 3.9 及以上。使用 root 配置转发、containerd、kubelet 和单机桥接网络。接入已有 1.37 控制面时只读取本机管理配置和集群状态。"},
		install: ops.ScriptSettings{Name: install, Type: "python", Description: "核验离线包并分阶段初始化 Kubernetes 控制面", ParamRules: create},
		check:   ops.ScriptSettings{Name: check, Type: "python", Description: "复核 Kubernetes API、控制面节点、CoreDNS 和 kube-proxy", ParamRules: fields},
		sources: map[string]string{
			install: strings.Join([]string{common, script("kubernetes/media.py"), script("kubernetes/host.py"), script("kubernetes/runtime.py"), script("kubernetes/control.py"), script("kubernetes/install.py")}, "\n"),
			check:   common + "\n" + script("kubernetes/check.py"),
		},
		defaults: map[string]string{"KUBE_PORT": "6443", "POD_CIDR": "10.244.0.0/16", "SERVICE_CIDR": "10.96.0.0/16"},
	}
}

// Reject invalid networks before staging the package. Only the node can
// check the live interfaces, routes and port owners.
func validateCluster(values map[string]string, install bool) error {
	host, err := netip.ParseAddr(values["KUBE_HOST"])
	if err != nil || !host.Is4() || !host.IsGlobalUnicast() {
		return ops.BasicInvalid("请输入集群内其他节点能访问的控制面 IPv4 地址")
	}
	if !install {
		return nil
	}
	switch values["KUBE_PORT"] {
	case "2379", "2380", "10248", "10249", "10250", "10256", "10257", "10259":
		return ops.BasicInvalid("API 端口与集群组件端口冲突")
	}
	subnet := func(field string, bits int) (netip.Prefix, bool) {
		block, parseErr := netip.ParsePrefix(values[field])
		return block, parseErr == nil && block.Addr().Is4() && block.Addr().IsGlobalUnicast() && block.Masked() == block && block.Bits() >= 12 && block.Bits() <= bits
	}
	pods, ok := subnet("POD_CIDR", 24)
	services, valid := subnet("SERVICE_CIDR", 28)
	if !ok || !valid {
		return ops.BasicInvalid("请填写 IPv4 网段，Pod 前缀为 12 至 24，服务前缀为 12 至 28")
	}
	if pods.Overlaps(services) || pods.Contains(host) || services.Contains(host) {
		return ops.BasicInvalid("Pod 和服务网段须互不重叠，且不包含控制面地址")
	}
	return nil
}
