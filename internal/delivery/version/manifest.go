package version

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
)

var (
	sha256HexPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	versionStrPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	templateVarRegex  = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	envParamKeyRegex  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)
)

// PlatformScriptEnvKeys lists the 6 fixed platform environment variables passed to every
// registered product-version host script (B01).
var PlatformScriptEnvKeys = []string{
	"HIOPS_ACTION",
	"HIOPS_SERVICE",
	"HIOPS_VERSION",
	"HIOPS_FROM_VERSION",
	"HIOPS_HOST",
	"HIOPS_ARTIFACT_DIR",
}

// IsReservedEnvKey mirrors internal/agent/operation.reservedEnvKey so manifest import rejects
// parameter keys that the Agent would refuse at execution time (B01).
func IsReservedEnvKey(key string) bool {
	switch key {
	case "PATH", "IFS", "ENV", "BASH_ENV", "SHELLOPTS", "BASHOPTS", "CDPATH", "GCONV_PATH", "LC_ALL", "LANG", "LOCPATH", "NLSPATH", "TMPDIR":
		return true
	}
	return strings.HasPrefix(key, "LD_") || strings.HasPrefix(key, "PYTHON")
}

// ValidScriptParamKey reports whether key can safely be passed as a shell/python environment variable to Agent.
func ValidScriptParamKey(key string) bool {
	return envParamKeyRegex.MatchString(key) && !IsReservedEnvKey(key)
}

// ParamRuleRegex returns a Go-RE2-compatible validation regex for a Manifest v2 parameter definition (B01).
// Note: Go regexp rejects repeat bounds > 1000; Agent enforces len(value) <= 2048 in code.
func ParamRuleRegex(paramType string, required bool) string {
	var base string
	switch strings.ToLower(strings.TrimSpace(paramType)) {
	case "int", "integer":
		base = `-?[0-9]{1,18}`
	case "bool", "boolean":
		base = `true|false`
	case "port":
		base = `[0-9]{1,5}`
	case "host_list":
		if required {
			return `[A-Za-z0-9.:,_-]+`
		}
		return `[A-Za-z0-9.:,_-]*`
	default:
		if required {
			return `[^\x00]+`
		}
		return `[^\x00]*`
	}
	if !required {
		return `(?:` + base + `)?`
	}
	return base
}

// ScriptReferencesParam reports whether script content references parameter key
// as a shell variable ($KEY / ${KEY...}) or Python environment lookup key.
func ScriptReferencesParam(scriptType, content, key string) bool {
	if content == "" || key == "" {
		return false
	}
	for _, suffix := range []string{"}", ":", "-", "+", "=", "?", "#", "%", "/"} {
		if strings.Contains(content, "${"+key+suffix) {
			return true
		}
	}
	needle := "$" + key
	for off := 0; off < len(content); {
		idx := strings.Index(content[off:], needle)
		if idx < 0 {
			break
		}
		end := off + idx + len(needle)
		if end == len(content) || !isParamIdentChar(content[end]) {
			return true
		}
		off = end
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(scriptType)), "py") {
		if strings.Contains(content, `"`+key+`"`) || strings.Contains(content, `'`+key+`'`) {
			return true
		}
	}
	return false
}

func isParamIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// ComputeScriptParamRules computes the Agent param_rules map for one product-version script:
//   - If sc.Params is non-empty, includes those declared keys with their manifest required flag;
//   - Otherwise includes all environment-scoped parameters plus service-scoped parameters for sc.Service,
//     keeping required=true for keys referenced by sc.Content and making unreferenced keys optional so
//     standalone template deployment neither fabricates nor leaks unrelated credentials;
//   - Always adds the 6 platform fixed environment variables (B01).
func ComputeScriptParamRules(sc ScriptEntry, params []ParamDefinition) map[string]string {
	rules := map[string]string{
		"HIOPS_ACTION":       `install|upgrade|rollback|uninstall|check`,
		"HIOPS_SERVICE":      `[^\x00]*`,
		"HIOPS_VERSION":      `[^\x00]*`,
		"HIOPS_FROM_VERSION": `[^\x00]*`,
		"HIOPS_HOST":         `[^\x00]*`,
		"HIOPS_ARTIFACT_DIR": `[^\x00]*`,
	}
	// Index parameter definitions visible to sc.Service (service scope overrides env scope if same key).
	visible := map[string]ParamDefinition{}
	for _, p := range params {
		if p.Scope != "service" {
			visible[p.Key] = p
		}
	}
	for _, p := range params {
		if p.Scope == "service" && strings.TrimSpace(p.Service) == strings.TrimSpace(sc.Service) {
			visible[p.Key] = p
		}
	}

	if len(sc.Params) > 0 {
		for _, k := range sc.Params {
			k = strings.TrimSpace(k)
			if k == "" || !ValidScriptParamKey(k) {
				continue
			}
			if def, ok := visible[k]; ok {
				rules[k] = ParamRuleRegex(def.Type, def.Required)
			} else {
				rules[k] = `[^\x00]*`
			}
		}
		return rules
	}

	for k, def := range visible {
		if !ValidScriptParamKey(k) {
			continue
		}
		required := def.Required && ScriptReferencesParam(sc.Type, sc.Content, k)
		rules[k] = ParamRuleRegex(def.Type, required)
	}
	return rules
}

// BuiltinPlanningParams are auto-generated from site planning / runtime context
// and therefore do not require manual parameter declarations in Manifest v2.
var BuiltinPlanningParams = map[string]bool{
	"limit":       true,
	"targetHosts": true,
	"hosts":       true,
	"env":         true,
	"appId":       true,
}

// malformedManifest says where the JSON is wrong. The decoder's own message
// stays private, since it can quote the file.
func malformedManifest(raw []byte, err error) error {
	line := func(offset int64) int { return 1 + bytes.Count(raw[:min(int(offset), len(raw))], []byte("\n")) }
	reason := httpx.Rejection("清单解析失败，请检查 JSON 格式和字段类型")
	if syntax, ok := errors.AsType[*json.SyntaxError](err); ok {
		reason = httpx.Rejectf("清单第 %d 行附近不是有效的 JSON", line(syntax.Offset))
	} else if typ, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		reason = "清单的最外层必须是 JSON 对象"
		if field := httpx.JSONTypeField(&ManifestV2{}, typ); field != "" {
			reason = httpx.Rejectf("清单第 %d 行 %s 的类型不对", line(typ.Offset), field)
		}
	}
	return fmt.Errorf("%w: %w", reason, err)
}

// unreadableFile tells a missing file from one the platform cannot read.
func unreadableFile(what string, err error) error {
	reason := httpx.Rejectf("%s读取失败，请检查它的类型和平台进程的读取权限", what)
	if errors.Is(err, fs.ErrNotExist) {
		reason = httpx.Rejectf("%s不存在", what)
	}
	return fmt.Errorf("%w: %w", reason, err)
}

// ParseAndValidateManifestV2 parses raw Manifest v2 JSON, rejects original vendor
// 3-level manifests, validates required SHA-256 digests, DAG dependencies, and
// optional Ed25519 signature (Decision D3 & D4).
func ParseAndValidateManifestV2(raw []byte, pubKey ed25519.PublicKey, requireSig bool) (ManifestV2, string, bool, error) {
	if len(raw) == 0 || len(raw) > 8<<20 {
		return ManifestV2{}, "", false, httpx.Rejection("清单文件为空或超出 8 MiB 上限")
	}
	// Reject legacy original vendor 3-level manifest keys immediately (方案 5.8).
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return ManifestV2{}, "", false, malformedManifest(raw, err)
	}
	for _, forbidden := range []string{"KittingID", "Product", "Artifacts"} {
		if _, exists := top[forbidden]; exists {
			return ManifestV2{}, "", false, httpx.Rejection("不支持的清单格式")
		}
	}
	if rawType, ok := top["Type"]; ok {
		var t string
		if json.Unmarshal(rawType, &t) == nil {
			switch strings.TrimSpace(t) {
			case "Solution", "Product", "Service-Product":
				return ManifestV2{}, "", false, httpx.Rejection("不支持的清单格式")
			}
		}
	}

	var m ManifestV2
	if err := json.Unmarshal(raw, &m); err != nil {
		return ManifestV2{}, "", false, malformedManifest(raw, err)
	}
	if m.FormatVersion != 2 {
		return ManifestV2{}, "", false, httpx.Rejection("清单 formatVersion 必须为 2")
	}
	m.Product = strings.TrimSpace(m.Product)
	m.Version = strings.TrimSpace(m.Version)
	if m.Product == "" || !versionStrPattern.MatchString(m.Product) {
		return ManifestV2{}, "", false, httpx.Rejection("清单缺少合法的产品标识 product")
	}
	if !versionStrPattern.MatchString(m.Version) {
		return ManifestV2{}, "", false, httpx.Rejection("清单版本号 version 格式无效")
	}
	if len(m.Artifactory) == 0 {
		return ManifestV2{}, "", false, httpx.Rejection("清单 artifactory 不能为空")
	}
	if len(m.Services) == 0 {
		return ManifestV2{}, "", false, httpx.Rejection("清单 services 不能为空")
	}

	// Validate mandatory SHA-256 on every artifact and unique artifact IDs.
	artByID := make(map[string]ArtifactEntry, len(m.Artifactory))
	for i := range m.Artifactory {
		a := &m.Artifactory[i]
		a.ID = strings.TrimSpace(a.ID)
		a.Path = strings.TrimSpace(a.Path)
		a.ChecksumSHA256 = strings.ToLower(strings.TrimSpace(a.ChecksumSHA256))
		if a.ID == "" {
			return ManifestV2{}, "", false, httpx.Rejectf("artifactory[%d] 缺少 id", i)
		}
		// IDs become file name prefixes inside the private staging directory.
		if strings.ContainsAny(a.ID, "/\\\x00") {
			return ManifestV2{}, "", false, httpx.Rejectf("artifactory[%d] 的 id 不能包含路径分隔符或空字符", i)
		}
		if _, dup := artByID[a.ID]; dup {
			return ManifestV2{}, "", false, httpx.Rejectf("artifactory 存在重复 id: %s", a.ID)
		}
		if a.Path == "" || strings.Contains(a.Path, "..") || strings.ContainsAny(a.Path, "\x00\\") {
			return ManifestV2{}, "", false, httpx.Rejectf("制品 %s 路径无效: %q", a.ID, a.Path)
		}
		if !sha256HexPattern.MatchString(a.ChecksumSHA256) {
			return ManifestV2{}, "", false, httpx.Rejectf("制品 %s 缺少有效的 SHA-256 摘要（清单第 2 版必填）", a.ID)
		}
		artByID[a.ID] = *a
	}

	// B15: Validate manifest-declared connections (unique names, valid type & urlParam).
	connByName := make(map[string]ConnectionSpec, len(m.Connections))
	for i := range m.Connections {
		c := &m.Connections[i]
		c.Name = strings.TrimSpace(c.Name)
		c.Type = strings.ToLower(strings.TrimSpace(c.Type))
		if c.Type == "" {
			c.Type = "postgres"
		}
		c.URLParam = strings.TrimSpace(c.URLParam)
		c.UserParam = strings.TrimSpace(c.UserParam)
		c.PasswordParam = strings.TrimSpace(c.PasswordParam)
		if c.Name == "" {
			return ManifestV2{}, "", false, httpx.Rejectf("connections[%d] 缺少连接名称 name", i)
		}
		if _, dup := connByName[c.Name]; dup {
			return ManifestV2{}, "", false, httpx.Rejectf("connections 存在重复连接名称: %s", c.Name)
		}
		if c.Type != "postgres" {
			return ManifestV2{}, "", false, httpx.Rejectf("连接 %s 的类型 %q 暂不支持（当前支持 postgres）", c.Name, c.Type)
		}
		if c.URLParam == "" && (!dbconn.ValidName(c.Name) || c.UserParam != "" || c.PasswordParam != "") {
			return ManifestV2{}, "", false, httpx.Rejectf("连接 %s 请使用有效登记名称，或同时声明 urlParam 参数名", c.Name)
		}
		connByName[c.Name] = *c
	}

	// Validate services and DAG dependencies (Decision D4).
	svcNames := make(map[string]bool, len(m.Services))
	for i := range m.Services {
		s := &m.Services[i]
		s.Name = strings.TrimSpace(s.Name)
		s.Connection = strings.TrimSpace(s.Connection)
		if s.Name == "" {
			return ManifestV2{}, "", false, httpx.Rejectf("services[%d] 缺少服务名", i)
		}
		if svcNames[s.Name] {
			return ManifestV2{}, "", false, httpx.Rejectf("服务名重复: %s", s.Name)
		}
		svcNames[s.Name] = true
		if s.SQLFile != "" && s.Connection == "" && len(m.Connections) > 1 {
			for _, conn := range m.Connections {
				if conn.RegisteredName() != "" {
					return ManifestV2{}, "", false, httpx.Rejectf("服务 %s 需指定已声明的数据库连接名称", s.Name)
				}
			}
		}
		if s.Connection != "" {
			if _, ok := connByName[s.Connection]; !ok {
				return ManifestV2{}, "", false, httpx.Rejectf("服务 %s 引用了未在 connections 中声明的连接 %q", s.Name, s.Connection)
			}
		}
		if s.Tier == "" {
			s.Tier = "M3"
		}
		if s.Tier != "M1" && s.Tier != "M2" && s.Tier != "M3" {
			return ManifestV2{}, "", false, httpx.Rejectf("服务 %s 的层级 %q 无效（仅支持 M1/M2/M3）", s.Name, s.Tier)
		}
		if s.DeployMode == "" {
			s.DeployMode = "template"
		}
		if s.DeployMode != "template" && s.DeployMode != "release" && s.DeployMode != "container" && s.DeployMode != "none" {
			return ManifestV2{}, "", false, httpx.Rejectf("服务 %s 的部署方式 %q 无效", s.Name, s.DeployMode)
		}
		if cm := strings.TrimSpace(s.ContainerManifest); cm != "" {
			if strings.ContainsAny(cm, "\r\n\x00\\") || strings.Contains(cm, "apiVersion:") || strings.Contains(cm, "..") {
				return ManifestV2{}, "", false, httpx.Rejectf("服务 %s 的 containerManifest 必须是版本包内的相对文件路径，不支持直接内联 YAML", s.Name)
			}
		}
		if s.DefaultReplicas <= 0 {
			s.DefaultReplicas = 1
		}
		if s.DeployTimeoutSeconds <= 0 {
			s.DeployTimeoutSeconds = 600
		}
		for _, ref := range s.ArtifactRefs {
			if _, ok := artByID[ref]; !ok {
				return ManifestV2{}, "", false, httpx.Rejectf("服务 %s 引用了不存在的制品 %s", s.Name, ref)
			}
		}
	}
	if err := validateServiceDAG(m.Services); err != nil {
		return ManifestV2{}, "", false, err
	}

	// Validate scripts have valid SHA-256, unique names, valid action, and max 1 script per (service, action) (B03).
	scriptNames := make(map[string]bool, len(m.Scripts))
	svcActionSeen := make(map[string]string, len(m.Scripts))
	for i := range m.Scripts {
		sc := &m.Scripts[i]
		sc.Name = strings.TrimSpace(sc.Name)
		sc.Service = strings.TrimSpace(sc.Service)
		sc.Action = NormalizeScriptAction(sc.Action)
		sc.SHA256 = strings.ToLower(strings.TrimSpace(sc.SHA256))
		if sc.Name == "" || scriptNames[sc.Name] {
			return ManifestV2{}, "", false, httpx.Rejectf("脚本名称为空或重复: %q", sc.Name)
		}
		if sc.Action == "" {
			return ManifestV2{}, "", false, httpx.Rejectf("脚本 %s 的动作类型无效（仅支持 install/upgrade/rollback/uninstall）", sc.Name)
		}
		scriptNames[sc.Name] = true
		if sc.Service != "" {
			pairKey := sc.Service + "|" + sc.Action
			if prevName, dup := svcActionSeen[pairKey]; dup {
				return ManifestV2{}, "", false, httpx.Rejectf("服务 %s 存在多个 %s 动作脚本（%s 与 %s），同一服务同一动作最多一个脚本", sc.Service, sc.Action, prevName, sc.Name)
			}
			svcActionSeen[pairKey] = sc.Name
		}
		if !sha256HexPattern.MatchString(sc.SHA256) {
			return ManifestV2{}, "", false, httpx.Rejectf("脚本 %s 缺少有效的 SHA-256 摘要", sc.Name)
		}
		if sc.Path == "" || strings.Contains(sc.Path, "..") || strings.ContainsAny(sc.Path, "\x00\\") {
			return ManifestV2{}, "", false, httpx.Rejectf("脚本 %s 路径无效: %q", sc.Name, sc.Path)
		}
	}

	// B01: Validate parameter keys (both manifest parameters and script.params) are legal non-reserved env vars.
	var badParamKeys []string
	seenBadKey := map[string]bool{}
	recordBadKey := func(k string) {
		// Only echo an environment identifier, never arbitrary manifest text.
		if !envParamKeyRegex.MatchString(k) {
			k = "格式无效的参数键"
		}
		if !seenBadKey[k] {
			seenBadKey[k] = true
			badParamKeys = append(badParamKeys, k)
		}
	}
	for i := range m.Parameters {
		m.Parameters[i].Key = strings.TrimSpace(m.Parameters[i].Key)
		if !ValidScriptParamKey(m.Parameters[i].Key) {
			recordBadKey(m.Parameters[i].Key)
		}
	}
	for i := range m.Scripts {
		for j := range m.Scripts[i].Params {
			m.Scripts[i].Params[j] = strings.TrimSpace(m.Scripts[i].Params[j])
			if !ValidScriptParamKey(m.Scripts[i].Params[j]) {
				recordBadKey(m.Scripts[i].Params[j])
			}
		}
	}
	if len(badParamKeys) > 0 {
		return ManifestV2{}, "", false, httpx.Rejection("清单参数键不能作为环境变量名或属于保留键：" + strings.Join(badParamKeys, "、"))
	}

	// B02 第 1 步: Host services with deployMode template/release must ship an executable deployment script.
	var undeployable []string
	for _, svc := range m.Services {
		if err := ValidateServiceDeployability(svc, m.Scripts); err != nil {
			undeployable = append(undeployable, err.Error())
		}
	}
	if len(undeployable) > 0 {
		return ManifestV2{}, "", false, httpx.Rejection(strings.Join(undeployable, "；"))
	}

	// Optional Ed25519 signature check (Decision D3: not mandatory by default).
	// Unmarshal a clean copy from raw so field normalization (e.g. default script action/tier)
	// never alters the signed canonical manifest bytes.
	signedVerified := false
	if m.Signature != "" || requireSig {
		if m.Signature == "" {
			return ManifestV2{}, "", false, httpx.Rejection("当前策略要求产品版本清单必须带有效签名")
		}
		if len(pubKey) != ed25519.PublicKeySize {
			if requireSig {
				return ManifestV2{}, "", false, httpx.Rejection("未配置用于验签的 Ed25519 公钥")
			}
		} else {
			var rawM ManifestV2
			if err := json.Unmarshal(raw, &rawM); err != nil || !VerifyManifestSignature(rawM, pubKey) {
				return ManifestV2{}, "", false, httpx.Rejection("产品版本清单签名校验失败（清单可能已被篡改）")
			}
			signedVerified = true
		}
	}

	sum := sha256.Sum256(raw)
	return m, hex.EncodeToString(sum[:]), signedVerified, nil
}

// NormalizeScriptAction normalizes a Manifest v2 script action (B03).
// Empty defaults to "install"; unknown values return "".
func NormalizeScriptAction(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "install":
		return "install"
	case "upgrade", "rollback", "uninstall":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

// SelectScriptForAction selects the matching script for a service and delivery plan action (B03):
//   - install / scale_out -> install
//   - upgrade -> upgrade, fallback to install
//   - rollback -> rollback, fallback to install
//   - remove / uninstall -> uninstall (no fallback)
func SelectScriptForAction(scripts []ScriptEntry, serviceName, planAction string) *ScriptEntry {
	svc := strings.TrimSpace(serviceName)
	var byAction = map[string]*ScriptEntry{}
	for i := range scripts {
		if strings.TrimSpace(scripts[i].Service) != svc {
			continue
		}
		act := NormalizeScriptAction(scripts[i].Action)
		if act != "" {
			if _, exists := byAction[act]; !exists {
				byAction[act] = &scripts[i]
			}
		}
	}
	switch strings.ToLower(strings.TrimSpace(planAction)) {
	case "upgrade":
		if sc := byAction["upgrade"]; sc != nil {
			return sc
		}
		return byAction["install"]
	case "rollback":
		if sc := byAction["rollback"]; sc != nil {
			return sc
		}
		return byAction["install"]
	case "remove", "uninstall":
		return byAction["uninstall"]
	default: // install, scale_out
		return byAction["install"]
	}
}

// ValidateServiceDeployability verifies that a service in a product version has a real
// executable deployment mechanism (script, SQL file, container manifest, or explicit deployMode="none").
// Prevents silent no-op success (B02 第 1 步).
func ValidateServiceDeployability(svc ServiceSpec, scripts []ScriptEntry) error {
	mode := strings.TrimSpace(svc.DeployMode)
	if mode == "none" {
		return nil
	}
	if mode == "container" || strings.TrimSpace(svc.ContainerManifest) != "" {
		if strings.TrimSpace(svc.ContainerManifest) == "" {
			return httpx.Rejectf("服务 %s 没有可执行的部署方式：容器服务缺少容器清单（containerManifest）", svc.Name)
		}
		return nil
	}
	if strings.TrimSpace(svc.SQLFile) != "" {
		return nil
	}
	if SelectScriptForAction(scripts, svc.Name, "install") != nil {
		return nil
	}
	return httpx.Rejectf("服务 %s 没有可执行的部署方式：版本里没有该服务的部署脚本、SQL 或容器清单", svc.Name)
}

// RegisteredName distinguishes name-only D26 entries from existing B15
// parameter declarations. Never silently replace a parameter-bound target.
func (c ConnectionSpec) RegisteredName() string {
	if c.URLParam != "" {
		return ""
	}
	return c.Name
}

// ResolveServiceConnection returns the manifest-declared ConnectionSpec for svc.
// When the manifest declares connections and svc names one (or there is a single postgres connection),
// declared is true. Otherwise it returns the legacy DB_JDBC_URL / DB_USERNAME / DB_PASSWORD fallback with declared=false (B15).
func ResolveServiceConnection(pv ProductVersion, svc ServiceSpec) (ConnectionSpec, bool) {
	connName := strings.TrimSpace(svc.Connection)
	if connName != "" {
		for _, c := range pv.Connections {
			if strings.TrimSpace(c.Name) == connName {
				return c, true
			}
		}
	}
	if len(pv.Connections) == 1 {
		return pv.Connections[0], true
	}
	return ConnectionSpec{
		Name:          "default",
		Type:          "postgres",
		URLParam:      "DB_JDBC_URL",
		UserParam:     "DB_USERNAME",
		PasswordParam: "DB_PASSWORD",
	}, false
}

// VerifyManifestSignature verifies the Ed25519 signature over canonical ManifestV2 JSON.
func VerifyManifestSignature(m ManifestV2, pub ed25519.PublicKey) bool {
	if m.Signature == "" || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(m.Signature)
	if err != nil {
		return false
	}
	cp := m
	cp.Signature = ""
	cp.SignatureAlg = ""
	payload, err := json.Marshal(cp)
	if err != nil {
		return false
	}
	return ed25519.Verify(pub, payload, sig)
}

func tierRankForDAG(tier string) int {
	switch strings.ToUpper(strings.TrimSpace(tier)) {
	case "1", "M1":
		return 1
	case "2", "M2":
		return 2
	default:
		return 3
	}
}

func validateServiceDAG(services []ServiceSpec) error {
	inDeg := make(map[string]int, len(services))
	adj := make(map[string][]string, len(services))
	tierByName := make(map[string]string, len(services))
	for _, s := range services {
		inDeg[s.Name] = 0
		tierByName[s.Name] = s.Tier
	}
	for _, s := range services {
		seen := map[string]bool{}
		for _, dep := range s.DependsOn {
			dep = strings.TrimSpace(dep)
			if dep == "" || seen[dep] {
				continue
			}
			if dep == s.Name {
				return httpx.Rejectf("服务 %s 不能依赖自身", s.Name)
			}
			depTier, ok := tierByName[dep]
			if !ok {
				return httpx.Rejectf("服务 %s 依赖不存在的服务 %s", s.Name, dep)
			}
			// Decision D4: tier is the outer barrier (M1 -> M2 -> M3); dependsOn may NOT point to a later tier.
			if tierRankForDAG(depTier) > tierRankForDAG(s.Tier) {
				return httpx.Rejectf("服务 %s（%s）不能依赖更晚层级的服务 %s（%s）", s.Name, s.Tier, dep, depTier)
			}
			seen[dep] = true
			adj[dep] = append(adj[dep], s.Name)
			inDeg[s.Name]++
		}
	}
	queue := make([]string, 0, len(services))
	for _, s := range services {
		if inDeg[s.Name] == 0 {
			queue = append(queue, s.Name)
		}
	}
	visited := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited++
		for _, nxt := range adj[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				queue = append(queue, nxt)
			}
		}
	}
	if visited != len(services) {
		var cyclic []string
		for _, s := range services {
			if inDeg[s.Name] > 0 {
				cyclic = append(cyclic, s.Name)
			}
		}
		return httpx.Rejectf("清单中服务依赖关系（dependsOn）存在循环依赖：%s", strings.Join(cyclic, "、"))
	}
	return nil
}

// validateTemplateParamRefs verifies that every ${VAR} referenced inside a service's template
// document is declared in manifest parameters (or is a built-in planning variable).
func validateTemplateParamRefs(service string, templateRaw []byte, definedParams map[string]bool) error {
	if len(templateRaw) == 0 {
		return nil
	}
	matches := templateVarRegex.FindAllSubmatch(templateRaw, -1)
	var missing []string
	seen := map[string]bool{}
	for _, m := range matches {
		name := string(m[1])
		if seen[name] || BuiltinPlanningParams[name] || definedParams[name] {
			continue
		}
		seen[name] = true
		missing = append(missing, name)
	}
	if len(missing) > 0 {
		return httpx.Rejectf("服务 %s 的模板引用了清单中未定义的参数：%s", service, strings.Join(missing, "、"))
	}
	return nil
}

// StreamVerifyAndCopyFile streams srcPath to dstPath using a fixed 256 KiB buffer (O(1) RAM),
// verifies size <= maxBytes and exact SHA-256 == expectedSHA256, and skips copy when dstPath
// already exists with identical size & SHA-256 (resumable transfer!).
func StreamVerifyAndCopyFile(srcRoot *os.Root, relSrc, dstPath, expectedSHA256 string, maxBytes int64) (int64, error) {
	expectedSHA256 = strings.ToLower(strings.TrimSpace(expectedSHA256))
	cleanRel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relSrc)), "/")
	if cleanRel == "" || strings.Contains(cleanRel, "..") {
		return 0, httpx.Rejectf("制品路径无效：%q", relSrc)
	}

	// Resumable shortcut: if destination file already exists with matching SHA-256, verify and reuse.
	if dstPath != "" {
		if st, err := os.Stat(dstPath); err == nil && st.Mode().IsRegular() && st.Size() <= maxBytes {
			if existingSum, sz, err := streamFileSHA256(dstPath, maxBytes); err == nil && existingSum == expectedSHA256 {
				// Still verify source exists & matches expected SHA-256 so tampering in source is always caught!
				srcSum, srcSz, sErr := streamRootFileSHA256(srcRoot, cleanRel, maxBytes)
				if sErr != nil {
					return 0, sErr
				}
				if srcSum != expectedSHA256 || srcSz != sz {
					return 0, httpx.Rejectf("制品 %s 摘要校验失败（源内容已被篡改：期望 %s，实际 %s）", cleanRel, expectedSHA256, srcSum)
				}
				return sz, nil
			}
		}
	}

	f, err := srcRoot.Open(filepath.FromSlash(cleanRel))
	if err != nil {
		return 0, unreadableFile("制品 "+cleanRel+" ", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return 0, httpx.Rejectf("制品 %s 不是普通文件", cleanRel)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return 0, httpx.Rejectf("制品 %s 大小（%d 字节）超过配置的搬运上限（%d 字节）", cleanRel, info.Size(), maxBytes)
	}

	hash := sha256.New()
	buf := make([]byte, 256<<10) // 256 KiB reusable buffer -> O(1) RAM
	var dstFile *os.File
	var tmpPath string
	var writer io.Writer = hash
	if dstPath != "" {
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
			return 0, err
		}
		tmpPath = dstPath + ".part"
		dstFile, err = os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return 0, err
		}
		writer = io.MultiWriter(dstFile, hash)
	}

	limit := info.Size() + 1
	if maxBytes > 0 && maxBytes+1 < limit {
		limit = maxBytes + 1
	}
	n, copyErr := io.CopyBuffer(writer, io.LimitReader(f, limit), buf)
	if dstFile != nil {
		if cerr := dstFile.Close(); cerr != nil && copyErr == nil {
			copyErr = cerr
		}
	}
	if copyErr != nil {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
		return 0, copyErr
	}
	if maxBytes > 0 && n > maxBytes {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
		return 0, httpx.Rejectf("制品 %s 超出配置的搬运上限（%d 字节）", cleanRel, maxBytes)
	}
	gotSHA := hex.EncodeToString(hash.Sum(nil))
	if gotSHA != expectedSHA256 {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
		return 0, httpx.Rejectf("制品 %s SHA-256 校验失败（期望 %s，实际 %s）", cleanRel, expectedSHA256, gotSHA)
	}
	if tmpPath != "" {
		if err := os.Rename(tmpPath, dstPath); err != nil {
			_ = os.Remove(tmpPath)
			return 0, err
		}
	}
	return n, nil
}

func streamFileSHA256(path string, maxBytes int64) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 256<<10)
	var r io.Reader = f
	if maxBytes > 0 {
		r = io.LimitReader(f, maxBytes+1)
	}
	n, err := io.CopyBuffer(h, r, buf)
	if err != nil {
		return "", 0, err
	}
	if maxBytes > 0 && n > maxBytes {
		return "", 0, httpx.Rejection("文件超出配置的大小上限")
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func streamRootFileSHA256(root *os.Root, rel string, maxBytes int64) (string, int64, error) {
	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return "", 0, unreadableFile("制品 "+rel+" ", err)
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 256<<10)
	var r io.Reader = f
	if maxBytes > 0 {
		r = io.LimitReader(f, maxBytes+1)
	}
	n, err := io.CopyBuffer(h, r, buf)
	if err != nil {
		return "", 0, err
	}
	if maxBytes > 0 && n > maxBytes {
		return "", 0, httpx.Rejectf("制品 %s 超出配置的搬运上限（%d 字节）", rel, maxBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
