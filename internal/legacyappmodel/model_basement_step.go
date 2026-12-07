package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"
)

type modelBasementSpec struct {
	Role, App, Address, Name, AgentHosts, Output string
	Config                                       ModelBasementConfig
	Timeout                                      int
}

type admittedBasementStep struct {
	Spec     modelBasementSpec
	Disabled bool   `json:"disabled,omitempty"`
	Result   string `json:"result,omitempty"`
}

func basementStepSpec(step document) (modelBasementSpec, error) {
	spec := modelBasementSpec{Role: step.string("type"), App: step.string("appid"), Name: step.string("hostName"),
		Address: step.string("ip"), Output: step.string("outParam"),
		Config: ModelBasementConfig{ArchType: step.string("archType"), RouterName: step.string("routerName"),
			AgentLoginAddr: step.string("agentLoginAddr"), RouterLoginAddr: step.string("routerLoginAddr"),
			LoginParentProtocol: step.string("loginParentProtocol"), ListenParentProtocol: step.string("listenParentProtocol"), NginxURL: step.string("nginxUrl")}}
	cfg := &spec.Config
	if !slices.Contains([]string{"agent", "master", "router"}, spec.Role) {
		return spec, modelError("基础组件类型须为 agent、master 或 router")
	}
	if val := step["masterEnableEncrypt"]; val != nil {
		flag, ok := val.(bool)
		if !ok {
			return spec, modelError("masterEnableEncrypt 须为布尔值")
		}
		cfg.MasterEnableEncrypt = &flag
	}
	if spec.Role == "master" && cfg.MasterEnableEncrypt == nil {
		return spec, modelError("Master 步骤须声明 masterEnableEncrypt")
	}
	if cfg.ArchType != "" && cfg.ArchType != "amd64" && cfg.ArchType != "arm64" {
		return spec, modelError("基础组件架构须为 amd64 或 arm64")
	}
	for _, proto := range []string{cfg.ListenParentProtocol, cfg.LoginParentProtocol} {
		if proto != "" && proto != "http" && proto != "tcp" {
			return spec, modelError("父路由协议须为 http 或 tcp")
		}
	}
	if value := step["routerChain"]; value != nil {
		raw, err := json.Marshal(value)
		if err != nil || json.Unmarshal(raw, &cfg.RouterChain) != nil {
			return spec, modelError("routerChain 须为字符串数组")
		}
	}
	for _, p := range []struct {
		key  string
		dest *int
	}{
		{"routerMqPort", &cfg.RouterMQPort}, {"routerHttpPort", &cfg.RouterHTTPPort}, {"masterPubPort", &cfg.MasterPubPort},
		{"masterRepPort", &cfg.MasterRepPort}, {"agentFilePort", &cfg.AgentFilePort},
	} {
		if step[p.key] == nil {
			continue
		}
		n, err := strconv.Atoi(step.string(p.key))
		if err != nil || n < 1 || n > 65535 {
			return spec, modelError("基础组件端口无效 " + p.key)
		}
		*p.dest = n
	}
	if step["timeOut"] != nil {
		n, err := strconv.Atoi(step.string("timeOut"))
		if err != nil || n < 0 || n > 604800 {
			return spec, modelError("基础组件超时秒数无效")
		}
		if n == 0 {
			n = originalControlTimeout
		}
		spec.Timeout = n
	}
	if spec.Role == "agent" {
		v := step["agentHosts"]
		if v == nil {
			return spec, modelError("Agent 步骤缺少 agentHosts")
		}
		switch hosts := v.(type) {
		case string:
			spec.AgentHosts = hosts
		default:
			raw, err := json.Marshal(hosts)
			if err != nil {
				return spec, modelError("agentHosts 格式无效")
			}
			spec.AgentHosts = string(raw)
		}
		if strings.TrimSpace(spec.AgentHosts) == "" {
			return spec, modelError("Agent 步骤缺少 agentHosts")
		}
	} else if !basementIdentity(spec.Name, spec.Address, true) {
		return spec, modelError("基础组件角色的主机名或 IPv4 地址无效")
	}
	return spec, nil
}

func basementIdentity(name, address string, expressions bool) bool {
	nameOK := len(name) <= 253 && installMinionHostName.MatchString(name)
	addrOK := validInstallMinionIP(address)
	if expressions {
		nameOK = nameOK || len(name) <= 512 && controlVariable.MatchString(name)
		addrOK = addrOK || len(address) <= 512 && controlVariable.MatchString(address)
	}
	return nameOK && addrOK
}

const basementHostInputLimit = 4 << 20

// Resolve an entire host-list reference before decoding. In a list literal
// resolve its host fields independently, preserving JSON quoting and order.
func (s service) resolveBasementStep(ctx context.Context, tx *sql.Tx, app string, job, run document, work runtimeWork, spec modelBasementSpec) (modelBasementSpec, []document, error) {
	cfg := &spec.Config
	cfg.RouterChain = slices.Clone(cfg.RouterChain)
	fields := []*string{&spec.App, &spec.Name, &spec.Address, &cfg.RouterName, &cfg.AgentLoginAddr}
	for i := range cfg.RouterChain {
		fields = append(fields, &cfg.RouterChain[i])
	}
	if err := s.resolveDeploymentFields(ctx, tx, app, job, run, work.inputs, fields, 1024); err != nil {
		return spec, nil, err
	}
	if spec.App != "" && spec.App != app {
		return spec, nil, modelError("基础组件的目标应用不属于本次部署")
	}
	if spec.Role != "agent" {
		if !basementIdentity(spec.Name, spec.Address, false) {
			return spec, nil, modelError("角色的登记主机名或地址无法解析")
		}
		return spec, []document{{"hostName": spec.Name, "ip": spec.Address}}, nil
	}
	src := strings.TrimSpace(spec.AgentHosts)
	fieldsForHosts, err := s.loadDeploymentFields(ctx, tx, app, job, run, work.inputs, []string{src})
	if err != nil {
		return spec, nil, err
	}
	literal := !strings.HasPrefix(src, "${")
	if !literal {
		if controlVariable.FindString(src) != src {
			return spec, nil, modelError("agentHosts 需要完整的主机数组引用")
		}
		src, err = fieldsForHosts.basementHostText(src, basementHostInputLimit)
		if err != nil {
			return spec, nil, err
		}
	}
	var hosts []document
	dec := json.NewDecoder(strings.NewReader(src))
	dec.UseNumber()
	if len(src) > basementHostInputLimit || dec.Decode(&hosts) != nil || len(hosts) == 0 || dec.Decode(new(any)) != io.EOF {
		return spec, nil, modelError("基础组件的 Agent 主机列表无效")
	}
	names, addresses := make(map[string]string), make(map[string]string)
	for _, h := range hosts {
		removeBasementHostSecrets(map[string]any(h), nil)
		if literal {
			if _, err := resolveBasementMetadata(h, fieldsForHosts); err != nil {
				return spec, nil, err
			}
		}
		name, addr := h.string("hostName"), h.string("ip")
		if !basementIdentity(name, addr, false) {
			return spec, nil, modelError("Agent 主机名或 IPv4 地址无效")
		}
		if names[name] != "" && names[name] != addr || addresses[addr] != "" && addresses[addr] != name {
			return spec, nil, modelError("Agent 的名称和地址存在冲突")
		}
		h["hostName"], h["ip"] = name, addr
		names[name], addresses[addr] = addr, name
	}
	return spec, hosts, nil
}
