package legacyappmodel

import (
	"errors"
	"net/http"
	"strings"
)

const IACExecScriptPath = IACJobPrefix + "/exec/script"

// ValidIACBuiltin matches only the commands already dispatched by Agent basicCheck.
func ValidIACBuiltin(command string) bool {
	switch command {
	case "hostname", "uptime", "uname -m", "uname -s":
		return true
	default:
		return false
	}
}

func (s service) useIACBuiltin(r *http.Request, command string) bool {
	if s.iacAgent.Observe == nil || !ValidIACBuiltin(command) {
		return false
	}
	cloud := s.provider.iacScriptCloud(r.PathValue("project"), appID(r))
	if cloud == nil || cloud.catalog.SaltAPIKey == "" {
		return true
	}
	_, err := cloud.registeredSaltCommand(r, "root", command)
	return err != nil
}

func (s service) executeIACBuiltin(r *http.Request, hosts []string, command string) (reply, error) {
	if !ValidIACBuiltin(command) {
		return reply{}, modelError("Go Agent 仅执行已支持的固定只读节点检查")
	}
	if s.iacAgent.Observe == nil {
		return reply{}, modelError("当前环境未配置 Go Agent 节点检查")
	}
	actual, err := s.iacAgent.Observe(r, hosts, command)
	if err != nil {
		var rejected IACScriptRejection
		if errors.As(err, &rejected) {
			return reply{}, modelError(rejected.Error())
		}
		return reply{}, err
	}
	if len(actual) != len(hosts) {
		return reply{}, modelError("节点检查未收到全部真实回执")
	}
	for _, host := range hosts {
		if actual[host] == "" {
			return reply{}, modelError("节点检查缺少目标主机文本")
		}
	}
	s.record(r, "iac.exec.script", strings.Join(hosts, ","))
	return reply{Code: "200", Data: actual}, nil
}
