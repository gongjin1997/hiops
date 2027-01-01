package software

import (
	"encoding/json"
	"errors"
	"strings"

	"hiops/internal/agentproto"
)

// TargetPlatform 描述软件包可以运行的平台。未标注的平台由方案登记时确定。
// 类型和构建可省略，发行版、版本和架构始终精确匹配。
type TargetPlatform struct {
	Distribution agentproto.LinuxRelease `json:"distribution" label:"Linux 发行版" required:"true"`
	Arch         string                  `json:"arch" label:"CPU 架构" required:"true"`
}

func Architecture(value string) string {
	switch strings.ToLower(value) {
	case "amd64", "x86_64":
		return "amd64"
	case "arm64", "aarch64":
		return "arm64"
	default:
		return ""
	}
}

func (p TargetPlatform) Valid() bool {
	return p.Distribution.Valid() && p.Arch != "" && p.Arch == Architecture(p.Arch)
}

func (p TargetPlatform) Covers(d agentproto.LinuxRelease, arch string) bool {
	a := p.Distribution
	return p.Arch == Architecture(arch) && a.ID == d.ID && a.Version == d.Version &&
		(a.Variant == "" || a.Variant == d.Variant) && (a.Build == "" || a.Build == d.Build)
}

func (p *TargetPlatform) Encode() string {
	if p == nil {
		return "{}"
	}
	data, _ := json.Marshal(p)
	return string(data)
}

func DecodePlatform(data []byte) (*TargetPlatform, error) {
	if string(data) == "{}" {
		return nil, nil
	}
	var p TargetPlatform
	if json.Unmarshal(data, &p) != nil || !p.Valid() {
		return nil, errors.New("invalid software platform")
	}
	return &p, nil
}
