package foundation

import (
	"regexp"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/ops"
)

const (
	offlineImage = "oci-image"
	imageKey     = "IMAGE_REF"
	imageRule    = `(?:localhost|[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*)(?::[1-9][0-9]{0,4})?(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)+:[\w][\w.-]{0,127}@sha256:[0-9a-f]{64}`
)

var imageRef = regexp.MustCompile("^" + imageRule + "$")

// An unqualified name may be silently rewritten by the runtime. Pin both
// the local tag and the immutable digest used by Kubernetes.
func validImageRef(ref string) bool {
	if !agentproto.ValidScriptParamValue(ref) || !imageRef.MatchString(ref) {
		return false
	}
	registry, _, _ := strings.Cut(ref, "/")
	if !strings.ContainsAny(registry, ".:") && registry != "localhost" {
		return false
	}
	if _, port, ok := strings.Cut(registry, ":"); ok && len(port) == 5 && port > "65535" {
		return false
	}
	return true
}

func imagePreset() preset {
	const install = "hiops.oci.install"
	const check = "hiops.oci.check"
	common := script("image/common.py") + "\n"
	return preset{
		FoundationPreset: FoundationPreset{Code: offlineImage, Name: "离线容器镜像", Version: "1.0", RequiredUser: "root", LocalOnly: true,
			Description: "在 HiOps 安装的 Kubernetes 节点预置一个 OCI 镜像。按镜像、系统和架构选择归档。接入已有只检查本机标签、摘要和容器运行时，其他节点需分别准备。",
			Outputs:     []string{imageKey}},
		install: ops.ScriptSettings{Name: install, Type: "python", Description: "核对 OCI 归档并将镜像导入本机 containerd", ParamRules: map[string]string{imageKey: imageRule, InstanceParam: `[a-f0-9]{32}`, "HIOPS_ARTIFACT_DIR": `/.+`}},
		check:   ops.ScriptSettings{Name: check, Type: "python", Description: "核对本机镜像与 Kubernetes 容器运行时使用的摘要", ParamRules: map[string]string{imageKey: imageRule}},
		sources: map[string]string{install: common + script("image/install.py"), check: common + script("image/check.py")},
	}
}
