package legacyagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

type RoleRuntimeConfig struct {
	StartKey     string              `json:"startKey"`
	StopKey      string              `json:"stopKey"`
	InstallKey   string              `json:"installKey,omitempty"`
	UpgradeKey   string              `json:"upgradeKey,omitempty"`
	UninstallKey string              `json:"uninstallKey,omitempty"`
	Targets      []RoleRuntimeTarget `json:"targets"`
}

type RoleRuntimeTarget struct {
	Role           string `json:"role"`
	DirectoryID    int    `json:"directoryId"`
	HostName       string `json:"hostName"`
	HostIP         string `json:"hostIp"`
	ParentID       int    `json:"parentId"`
	ParentHostName string `json:"parentHostName,omitempty"`
	SSHPort        int    `json:"sshPort,omitempty"`
	ArchType       string `json:"archType,omitempty"`
	PasswordFile   string `json:"passwordFile,omitempty"`
}

type siteRoleID struct {
	role string
	id   int
}

func siteRoleTable(role string) string {
	switch role {
	case "agent":
		return agentTable.name
	case "master":
		return masters.name
	case "router":
		return routers.name
	default:
		return ""
	}
}

func validSiteRoleHost(value string) bool {
	return len(value) <= 64 && hostNamePattern.MatchString(value)
}

func configuredSiteRoles(config HeartbeatProviderConfig) (map[siteRoleID]RoleRuntimeTarget, error) {
	runtime := config.RoleRuntime
	if runtime == nil {
		return nil, nil
	}
	bad := errors.New("invalid site role Runtime binding")
	keys := map[string]bool{}
	for _, key := range []string{config.AgentKey, config.RouterKey, config.ReportKey, config.LoginKey, config.Token} {
		keys[key] = true
	}
	if !heartbeatHeader(runtime.StartKey) || !heartbeatHeader(runtime.StopKey) ||
		runtime.StartKey == runtime.StopKey || keys[runtime.StartKey] || keys[runtime.StopKey] ||
		len(runtime.Targets) < 1 || len(runtime.Targets) > 1000 {
		return nil, bad
	}
	keys[runtime.StartKey] = true
	keys[runtime.StopKey] = true
	for _, key := range []string{runtime.InstallKey, runtime.UpgradeKey, runtime.UninstallKey} {
		if key == "" {
			continue
		}
		if !heartbeatHeader(key) || keys[key] {
			return nil, bad
		}
		keys[key] = true
	}
	targets := make(map[siteRoleID]RoleRuntimeTarget, len(runtime.Targets))
	for _, target := range runtime.Targets {
		key := siteRoleID{target.Role, target.DirectoryID}
		ip, err := netip.ParseAddr(target.HostIP)
		if siteRoleTable(target.Role) == "" || target.DirectoryID < 1 || target.DirectoryID > 2147483647 ||
			targets[key].DirectoryID != 0 || !validSiteRoleHost(target.HostName) ||
			err != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsMulticast() || ip.String() != target.HostIP {
			return nil, bad
		}
		root := target.Role == "router" && target.ParentID == -1
		if root {
			if target.ParentHostName != "" || target.PasswordFile != "" {
				return nil, bad
			}
		} else if target.ParentID < 1 || target.ParentID > 2147483647 ||
			target.Role == "router" && target.ParentID == target.DirectoryID || !validSiteRoleHost(target.ParentHostName) {
			return nil, bad
		}
		if target.PasswordFile == "" {
			if target.SSHPort != 0 || target.ArchType != "" {
				return nil, bad
			}
		} else if !filepath.IsAbs(target.PasswordFile) || target.SSHPort < 1 || target.SSHPort > 65535 ||
			len(target.ArchType) > 32 || !hostNamePattern.MatchString(target.ArchType) {
			return nil, bad
		}
		targets[key] = target
	}
	return targets, nil
}

func siteRolePassword(path string) (string, error) {
	failure := errors.New("站点未提供可读取的私有启动凭据")
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", failure
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || (info.Mode().Perm() != 0400 && info.Mode().Perm() != 0600) {
		return "", failure
	}
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(raw) > 4096 || !utf8.Valid(raw) {
		return "", failure
	}
	password := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if strings.TrimSpace(password) == "" || strings.ContainsFunc(password, unicode.IsControl) {
		return "", failure
	}
	return password, nil
}

func validSiteRoleAction(action string) bool {
	switch action {
	case "start", "stop", "install", "upgrade", "uninstall":
		return true
	default:
		return false
	}
}

func (p *HeartbeatProvider) siteRoleActionKey(action string) string {
	if p == nil || p.config.RoleRuntime == nil {
		return ""
	}
	switch action {
	case "start":
		return p.config.RoleRuntime.StartKey
	case "stop":
		return p.config.RoleRuntime.StopKey
	case "install":
		return p.config.RoleRuntime.InstallKey
	case "upgrade":
		return p.config.RoleRuntime.UpgradeKey
	case "uninstall":
		return p.config.RoleRuntime.UninstallKey
	default:
		return ""
	}
}

func siteRoleActionLabel(action string) string {
	switch action {
	case "start":
		return "启动"
	case "stop":
		return "停止"
	case "install":
		return "安装"
	case "upgrade":
		return "更新软件"
	case "uninstall":
		return "卸载"
	default:
		return "运维"
	}
}

type siteRoleRequest struct {
	Role           string   `json:"softwareType"`
	Sync           bool     `json:"sync"`
	RouterName     string   `json:"routerName,omitempty"`
	Agents         []string `json:"agents,omitempty"`
	HostIP         string   `json:"ip,omitempty"`
	Account        string   `json:"account,omitempty"`
	Password       string   `json:"passWord,omitempty"`
	SSHPort        int      `json:"sshPort,omitempty"`
	ArchType       string   `json:"archType,omitempty"`
	AgentLoginAddr string   `json:"agentLoginAddr,omitempty"`
	AgentFilePort  string   `json:"agentFilePort,omitempty"`
	MasterPubPort  string   `json:"masterPubPort,omitempty"`
	MasterRepPort  string   `json:"masterRepPort,omitempty"`
	RouterMqPort   string   `json:"routerMqPort,omitempty"`
}

func siteRoleBody(target RoleRuntimeTarget, before siteRoleTopology, action string, password string) siteRoleRequest {
	body := siteRoleRequest{Role: target.Role, Sync: true}
	switch action {
	case "start":
		body.RouterName, body.HostIP = target.ParentHostName, target.HostIP
		body.Account, body.Password = "root", password
		body.SSHPort, body.ArchType = target.SSHPort, target.ArchType
	case "install":
		body.RouterName, body.HostIP = target.ParentHostName, target.HostIP
		body.Account, body.Password = "root", password
		body.SSHPort, body.ArchType = target.SSHPort, target.ArchType
		switch target.Role {
		case "agent":
			body.AgentLoginAddr = before.parent.ip + ":" + strconv.Itoa(before.parent.repPort)
			body.AgentFilePort = strconv.Itoa(before.target.tcpPort)
		case "master":
			body.MasterPubPort = strconv.Itoa(before.target.pubPort)
			body.MasterRepPort = strconv.Itoa(before.target.repPort)
		case "router":
			body.RouterMqPort = strconv.Itoa(before.target.tcpPort)
		}
	case "upgrade":
		switch target.Role {
		case "agent":
			body.RouterName = before.router.name
			body.Agents = []string{target.HostName}
		case "master":
			body.RouterName = target.ParentHostName
		case "router":
			body.RouterName = target.HostName
		}
	default:
		switch target.Role {
		case "agent":
			body.Agents = []string{target.HostName}
		case "master":
			body.RouterName = target.ParentHostName
		case "router":
			body.RouterName = target.HostName
		}
	}
	return body
}

type siteRoleOutcome struct {
	state, log string
}

func (p *HeartbeatProvider) performSiteRole(ctx context.Context, actor, role, targetHost, action string, body siteRoleRequest) siteRoleOutcome {
	wire, err := json.Marshal(body)
	if err != nil {
		return siteRoleOutcome{"fail", "节点运维请求格式无效"}
	}
	key, title := p.siteRoleActionKey(action), siteRoleActionLabel(action)
	if key == "" {
		return siteRoleOutcome{"fail", title + "请求未配置"}
	}
	failed := siteRoleOutcome{"fail", title + "请求发送失败"}
	unknown := siteRoleOutcome{"unknown", providerUncertain}
	token, err := p.credential(ctx, actor, "")
	if err != nil {
		return failed
	}
	oldToken := token
	status, data, err := p.requestWithLimit(ctx, key, actor, token, wire, 64<<10)
	if err == nil && status == http.StatusUnauthorized && p.config.LoginKey != "" {
		token, err = p.credential(ctx, actor, token)
		if err != nil {
			return failed
		}
		status, data, err = p.requestWithLimit(ctx, key, actor, token, wire, 64<<10)
	}
	if err != nil || status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout {
		return unknown
	}
	if status != http.StatusOK {
		return failed
	}
	code, message, nestedData, ok := decodeSiteRoleResultWithData(data)
	if !ok {
		return unknown
	}
	secrets := []string{body.Password, p.config.LoginAuth, p.config.Token, oldToken, token,
		p.config.RoleRuntime.StartKey, p.config.RoleRuntime.StopKey,
		p.config.RoleRuntime.InstallKey, p.config.RoleRuntime.UpgradeKey, p.config.RoleRuntime.UninstallKey,
		p.config.LoginKey}
	message = redactSiteRoleLog(message, secrets...)
	if code != 0 {
		return siteRoleOutcome{"fail", message}
	}
	if action == "install" && (role == "master" || role == "router") {
		return evaluateSiteInstallData(nestedData, targetHost, secrets...)
	}
	return siteRoleOutcome{"success", message}
}

func evaluateSiteInstallData(raw json.RawMessage, targetHost string, secrets ...string) siteRoleOutcome {
	if len(raw) == 0 || string(raw) == "null" {
		return siteRoleOutcome{"fail", "安装结果为空"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return siteRoleOutcome{"unknown", providerUncertain}
	}
	entries := make(map[string]json.RawMessage)
	for dec.More() {
		tok, err := dec.Token()
		k, ok := tok.(string)
		if err != nil || !ok || entries[k] != nil {
			return siteRoleOutcome{"unknown", providerUncertain}
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return siteRoleOutcome{"unknown", providerUncertain}
		}
		entries[k] = val
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') || dec.Decode(new(any)) != io.EOF {
		return siteRoleOutcome{"unknown", providerUncertain}
	}
	if len(entries) == 0 {
		return siteRoleOutcome{"fail", "安装结果为空"}
	}
	if len(entries) != 1 {
		return siteRoleOutcome{"fail", "安装结果非法"}
	}
	rawVal, ok := entries[targetHost]
	if !ok || len(rawVal) == 0 || string(rawVal) == "null" {
		return siteRoleOutcome{"unknown", providerUncertain}
	}
	var text string
	if json.Unmarshal(rawVal, &text) != nil {
		return siteRoleOutcome{"unknown", providerUncertain}
	}
	if strings.EqualFold(strings.TrimSpace(text), "success") {
		return siteRoleOutcome{"success", "success"}
	}
	detail := redactSiteRoleLog(strings.TrimSpace(text), secrets...)
	if detail == "" {
		detail = providerUncertain
	}
	return siteRoleOutcome{"unknown", detail}
}

func decodeSiteRoleResult(data []byte) (int, string, bool) {
	code, message, _, ok := decodeSiteRoleResultWithData(data)
	return code, message, ok
}

func decodeSiteRoleResultWithData(data []byte) (int, string, json.RawMessage, bool) {
	if len(data) == 0 || len(data) > 64<<10 {
		return 0, "", nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return 0, "", nil, false
	}
	var status, message string
	var nestedData json.RawMessage
	seen := make(map[string]bool)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return 0, "", nil, false
		}
		seen[key] = true
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return 0, "", nil, false
		}
		switch key {
		case "status":
			status = string(raw)
			if strings.HasPrefix(status, "\"") && json.Unmarshal(raw, &status) != nil {
				return 0, "", nil, false
			}
		case "msg":
			if json.Unmarshal(raw, &message) != nil {
				return 0, "", nil, false
			}
		case "data":
			nestedData = raw
		}
	}
	end, err := dec.Token()
	code, invalid := strconv.Atoi(status)
	return code, message, nestedData, invalid == nil && err == nil && end == json.Delim('}') && dec.Decode(new(any)) == io.EOF
}

func redactSiteRoleLog(message string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[已隐藏]")
		}
	}
	message = strings.Map(func(value rune) rune {
		if unicode.IsControl(value) && value != '\n' && value != '\t' {
			return -1
		}
		return value
	}, message)
	if len(message) > 4096 {
		message = strings.ToValidUTF8(message[:4096], "")
	}
	return message
}

// HasSiteAgentMaintenance requires an intentionally configured site runtime
// maintenance key or external provider and the exact registered directory identity.
func HasSiteAgentMaintenance(p *HeartbeatProvider, project, app string, id int, name, address string) bool {
	if !p.Matches(project, app) {
		return false
	}
	hasRuntime := p.config.RoleRuntime != nil && (p.config.RoleRuntime.InstallKey != "" ||
		p.config.RoleRuntime.UpgradeKey != "" || p.config.RoleRuntime.UninstallKey != "")
	if !hasRuntime && readProvider() == nil {
		return false
	}
	target, ok := p.siteRoles[siteRoleID{"agent", id}]
	return ok && target.HostName == name && target.HostIP == address
}

// HasSiteAgentMaintenanceAction matches when the specific maintenance action is
// configured on the site Runtime or the external lifecycle provider is present.
func HasSiteAgentMaintenanceAction(p *HeartbeatProvider, project, app, action string, id int, name, address string) bool {
	if !p.Matches(project, app) {
		return false
	}
	if p.siteRoleActionKey(action) == "" && readProvider() == nil {
		return false
	}
	target, ok := p.siteRoles[siteRoleID{"agent", id}]
	return ok && target.HostName == name && target.HostIP == address
}
