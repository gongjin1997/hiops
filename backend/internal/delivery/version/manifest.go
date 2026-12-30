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
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/kubeyaml"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
)

var (
	sha256HexPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	versionStrPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// ParamPlaceholder matches a product parameter inside a template, manifest or check target.
	ParamPlaceholder = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// ExpandParams substitutes the original references exactly once. Values are
// data, even if they contain another placeholder. Never return a partial target.
func ExpandParams(raw string, params map[string]string) (string, []string) {
	if !strings.Contains(raw, "${") {
		return raw, nil
	}
	var missing []string
	out := ParamPlaceholder.ReplaceAllStringFunc(raw, func(token string) string {
		key := token[2 : len(token)-1]
		value := params[key]
		if strings.TrimSpace(value) == "" {
			missing = append(missing, key)
		}
		return value
	})
	if len(missing) > 0 {
		slices.Sort(missing)
		return "", slices.Compact(missing)
	}
	return out, nil
}

var platformScriptRules = map[string]string{
	"HIOPS_ACTION":       `install|upgrade|rollback|uninstall|check`,
	"HIOPS_SERVICE":      `[^\x00]*`,
	"HIOPS_VERSION":      `[^\x00]*`,
	"HIOPS_FROM_VERSION": `[^\x00]*`,
	"HIOPS_HOST":         `[^\x00]*`,
	"HIOPS_ARTIFACT_DIR": `[^\x00]*`,
}

// IsPlatformScriptParam marks values supplied by the platform per target.
func IsPlatformScriptParam(key string) bool {
	_, ok := platformScriptRules[key]
	return ok
}

// 导入默认值、现场保存和脚本登记共用同一组格式。节点按完整字符串匹配。
type paramFormat struct {
	expression string
	match      *regexp.Regexp
	hint       string
}

func newParamFormat(expression, hint string) paramFormat {
	return paramFormat{expression, regexp.MustCompile("^(?:" + expression + ")$"), hint}
}

var paramFormats = map[string]paramFormat{
	"string":    newParamFormat(`[^\x00]+`, "不能包含空字符"),
	"secret":    newParamFormat(`[^\x00]+`, "不能包含空字符"),
	"int":       newParamFormat(`-?[0-9]{1,18}`, "需要填写不超过 18 位的整数"),
	"bool":      newParamFormat(`true|false`, "需要填写 true 或 false"),
	"port":      newParamFormat(`[0-9]{1,5}`, "需要填写 1 到 65535 之间的端口"),
	"host_list": newParamFormat(`[A-Za-z0-9.:,_-]+`, "只能使用英文、数字、点、冒号、逗号、下划线和连字符"),
	"jdbc":      newParamFormat(`[^\x00]+`, "需要填写 PostgreSQL 连接串"),
}

// ValueIssue validates a value without quoting it. Callers handle missing required inputs.
func (p ParamDefinition) ValueIssue(value string) string {
	rule, ok := paramFormats[p.Type]
	if !ok {
		return "的类型不在清单允许的范围内"
	}
	if value == "" {
		return ""
	}
	if !rule.match.MatchString(value) {
		return rule.hint
	}
	switch p.Type {
	case "port":
		if port, err := strconv.ParseUint(value, 10, 16); err != nil || port == 0 {
			return rule.hint
		}
	case "jdbc":
		if _, err := sqlstep.TargetDSN(value, "", ""); err != nil {
			return rule.hint
		}
	}
	return ""
}

func (p ParamDefinition) scriptRule(required bool) string {
	base := paramFormats[p.Type].expression
	if !required {
		return "(?:" + base + ")?"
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
	rules := maps.Clone(platformScriptRules)
	visible := serviceParameters(params, sc.Service)

	if len(sc.Params) > 0 {
		for _, k := range sc.Params {
			k = strings.TrimSpace(k)
			if IsPlatformScriptParam(k) || !agentproto.ValidScriptParamName(k) {
				continue
			}
			if def, ok := visible[k]; ok {
				rules[k] = def.scriptRule(def.Required)
			} else {
				rules[k] = `[^\x00]*`
			}
		}
		return rules
	}

	for k, def := range visible {
		if IsPlatformScriptParam(k) || !agentproto.ValidScriptParamName(k) {
			continue
		}
		used := ScriptReferencesParam(sc.Type, sc.Content, k)
		if sc.Action == "prepare" && !used {
			continue
		}
		required := def.Required && used
		rules[k] = def.scriptRule(required)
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
}

// ParseAndValidateManifestV2 parses raw Manifest v2 JSON, rejects original vendor
// 3-level manifests, validates required SHA-256 digests, DAG dependencies, and
// optional Ed25519 signature (Decision D3 & D4).
func ParseAndValidateManifestV2(raw []byte, pubKey ed25519.PublicKey, requireSig bool) (ManifestV2, string, bool, error) {
	if len(raw) == 0 || len(raw) > 8<<20 {
		return ManifestV2{}, "", false, httpx.Rejection("清单文件为空或超出 8 MiB 上限")
	}
	var m ManifestV2
	if err := httpx.StrictJSON(bytes.NewReader(raw), &m); err != nil {
		return ManifestV2{}, "", false, fmt.Errorf("解析清单第 2 版失败: %w", err)
	}
	if m.FormatVersion != 2 {
		return ManifestV2{}, "", false, httpx.Rejection("清单 formatVersion 必须为 2")
	}
	// Check the original values before applying defaults or normalizing fields.
	if requireSig && m.Signature == "" {
		return ManifestV2{}, "", false, httpx.Rejection("当前策略要求产品版本清单必须带有效签名")
	}
	if requireSig && len(pubKey) != ed25519.PublicKeySize {
		return ManifestV2{}, "", false, httpx.Rejection("未配置用于验签的 Ed25519 公钥")
	}
	signedVerified := m.Signature != "" && len(pubKey) == ed25519.PublicKeySize
	if signedVerified && !VerifyManifestSignature(m, pubKey) {
		return ManifestV2{}, "", false, httpx.Rejection("产品版本清单签名校验失败（清单可能已被篡改）")
	}
	m.Product = strings.TrimSpace(m.Product)
	m.Version = strings.TrimSpace(m.Version)
	if m.Product == "" || !versionStrPattern.MatchString(m.Product) {
		return ManifestV2{}, "", false, httpx.Rejection("清单缺少合法的产品标识 product")
	}
	if !versionStrPattern.MatchString(m.Version) {
		return ManifestV2{}, "", false, httpx.Rejection("清单版本号 version 格式无效")
	}
	if len(m.Services) == 0 {
		return ManifestV2{}, "", false, httpx.Rejection("清单 services 不能为空")
	}

	// Validate mandatory SHA-256 on every artifact and unique artifact IDs.
	for i := range m.Artifactory {
		a := &m.Artifactory[i]
		a.ID = strings.TrimSpace(a.ID)
		a.Type = strings.ToLower(strings.TrimSpace(a.Type))
		a.ServiceName = strings.TrimSpace(a.ServiceName)
		a.Path = strings.TrimSpace(a.Path)
		a.ChecksumSHA256 = strings.ToLower(strings.TrimSpace(a.ChecksumSHA256))
		if a.ID == "" {
			return ManifestV2{}, "", false, fmt.Errorf("artifactory[%d] 缺少 id", i)
		}
		if strings.ContainsAny(a.ID, "/\\\x00") {
			return ManifestV2{}, "", false, fmt.Errorf("artifactory[%d] 的 id 不能包含路径分隔符或空字符", i)
		}
		if a.Path == "" || strings.Contains(a.Path, "..") || strings.ContainsAny(a.Path, "\x00\\") {
			return ManifestV2{}, "", false, fmt.Errorf("制品 %s 路径无效: %q", a.ID, a.Path)
		}
		if !sha256HexPattern.MatchString(a.ChecksumSHA256) {
			return ManifestV2{}, "", false, fmt.Errorf("制品 %s 缺少有效的 SHA-256 摘要（清单第 2 版必填）", a.ID)
		}
	}

	// B15: Validate manifest-declared connections (unique names, valid type & urlParam).
	connByName := make(map[string]bool, len(m.Connections))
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
			return ManifestV2{}, "", false, fmt.Errorf("connections[%d] 缺少连接名称 name", i)
		}
		if connByName[c.Name] {
			return ManifestV2{}, "", false, fmt.Errorf("connections 存在重复连接名称: %s", c.Name)
		}
		if c.Type != "postgres" {
			return ManifestV2{}, "", false, fmt.Errorf("连接 %s 的类型 %q 暂不支持（当前支持 postgres）", c.Name, c.Type)
		}
		if c.URLParam == "" && (!dbconn.ValidName(c.Name) || c.UserParam != "" || c.PasswordParam != "") {
			return ManifestV2{}, "", false, fmt.Errorf("连接 %s 请使用有效登记名称，或同时声明 urlParam 参数名", c.Name)
		}
		connByName[c.Name] = true
	}

	// Validate services and DAG dependencies (Decision D4).
	templateRefs := make(map[string]bool)
	installs := map[string]bool{}
	for _, sc := range m.Scripts {
		if manifestScriptAction(sc.Action) == "install" {
			installs[strings.TrimSpace(sc.Service)] = true
		}
	}
	for i := range m.Services {
		s := &m.Services[i]
		s.Name = strings.TrimSpace(s.Name)
		s.SQLFile = strings.TrimSpace(s.SQLFile)
		s.SQLRollbackFile = strings.TrimSpace(s.SQLRollbackFile)
		s.ContainerManifest = strings.TrimSpace(s.ContainerManifest)
		s.Connection = strings.TrimSpace(s.Connection)
		s.TemplateRef = strings.TrimSpace(s.TemplateRef)
		if s.Name == "" {
			return ManifestV2{}, "", false, fmt.Errorf("services[%d] 缺少服务名", i)
		}
		var resourceErrors httpx.FieldErrors
		ValidateResourceSpec(s.DefaultSpec, "defaultSpec", &resourceErrors)
		if err := resourceErrors.Err(); err != nil {
			return ManifestV2{}, "", false, fmt.Errorf("服务 %s 的默认规格无效，%w", s.Name, err)
		}
		s.DependsOn = dependencyNames(s.DependsOn)
		if s.Connection != "" && !connByName[s.Connection] {
			return ManifestV2{}, "", false, fmt.Errorf("服务 %s 引用了未在 connections 中声明的连接 %q", s.Name, s.Connection)
		}
		if strings.TrimSpace(s.SQLFile) != "" && s.Connection == "" {
			return ManifestV2{}, "", false, fmt.Errorf("服务 %s 需指定已声明的数据库连接名称", s.Name)
		}
		if s.Tier == "" {
			s.Tier = "M3"
		}
		if s.DeployMode == "" {
			switch {
			case s.SQLFile != "":
				s.DeployMode = "database"
			case s.ContainerManifest != "" && (s.TemplateRef != "" || installs[s.Name]):
				s.DeployMode = "dual"
			case s.ContainerManifest != "":
				s.DeployMode = "container"
			default:
				s.DeployMode = "host"
			}
		}
		if s.TemplateRef != "" {
			if !s.Supports("host") && !s.Supports("database") {
				return ManifestV2{}, "", false, httpx.Rejection(fmt.Sprintf("服务 %s 的模板只适用于主机或数据库", s.Name))
			}
			if templateRefs[s.TemplateRef] {
				return ManifestV2{}, "", false, httpx.Rejection("不同服务的模板参数作用域独立，请为各服务指定不同的 templateRef")
			}
			templateRefs[s.TemplateRef] = true
		}
		if cm := strings.TrimSpace(s.ContainerManifest); cm != "" {
			if strings.ContainsAny(cm, "\r\n\x00\\") || strings.Contains(cm, "apiVersion:") || strings.Contains(cm, "..") {
				return ManifestV2{}, "", false, httpx.Rejection(fmt.Sprintf("服务 %s 的 containerManifest 必须是版本包内的相对文件路径，不支持直接内联 YAML", s.Name))
			}
		}
		if s.DefaultReplicas <= 0 {
			s.DefaultReplicas = 1
		}
		if s.DeployTimeoutSeconds == 0 {
			s.DeployTimeoutSeconds = 600
		}
	}
	index, err := IndexDeployment(m.Services, m.Artifactory)
	if err != nil {
		return ManifestV2{}, "", false, err
	}
	if _, err := serviceOrder(m.Services, false, true); err != nil {
		return ManifestV2{}, "", false, err
	}

	// Validate scripts have valid SHA-256, unique names, valid action, and max 1 script per (service, action) (B03).
	scriptNames := make(map[string]bool, len(m.Scripts))
	type serviceAction struct{ service, action string }
	svcActionSeen := make(map[serviceAction]string, len(m.Scripts))
	for i := range m.Scripts {
		sc := &m.Scripts[i]
		sc.Name = strings.TrimSpace(sc.Name)
		sc.Service = strings.TrimSpace(sc.Service)
		sc.Action = manifestScriptAction(sc.Action)
		sc.SHA256 = strings.ToLower(strings.TrimSpace(sc.SHA256))
		if sc.Name == "" || scriptNames[sc.Name] {
			return ManifestV2{}, "", false, fmt.Errorf("脚本名称为空或重复: %q", sc.Name)
		}
		if sc.Action == "" {
			return ManifestV2{}, "", false, fmt.Errorf("脚本 %s 的动作类型无效（仅支持 install/upgrade/rollback/uninstall）", sc.Name)
		}
		scriptNames[sc.Name] = true
		if sc.Service != "" {
			pairKey := serviceAction{sc.Service, sc.Action}
			if prevName, dup := svcActionSeen[pairKey]; dup {
				return ManifestV2{}, "", false, fmt.Errorf("服务 %s 存在多个 %s 动作脚本（%s 与 %s），同一服务同一动作最多一个脚本", sc.Service, sc.Action, prevName, sc.Name)
			}
			svcActionSeen[pairKey] = sc.Name
		}
		if !sha256HexPattern.MatchString(sc.SHA256) {
			return ManifestV2{}, "", false, fmt.Errorf("脚本 %s 缺少有效的 SHA-256 摘要", sc.Name)
		}
		if sc.Path == "" || strings.Contains(sc.Path, "..") || strings.ContainsAny(sc.Path, "\x00\\") {
			return ManifestV2{}, "", false, fmt.Errorf("脚本 %s 路径无效: %q", sc.Name, sc.Path)
		}
	}

	if err := m.validateParameters(index.Services); err != nil {
		return ManifestV2{}, "", false, err
	}

	// 模板内联脚本随制品一起校验。其余主机服务必须直接声明安装脚本。
	var undeployable []string
	for _, svc := range m.Services {
		if err := svc.CheckDeployment(svc.TemplateRef != "" || svcActionSeen[serviceAction{svc.Name, "install"}] != ""); err != nil {
			undeployable = append(undeployable, err.Error())
		}
	}
	if len(undeployable) > 0 {
		return ManifestV2{}, "", false, errors.New(strings.Join(undeployable, "；"))
	}

	sum := sha256.Sum256(raw)
	return m, hex.EncodeToString(sum[:]), signedVerified, nil
}

func (m *ManifestV2) validateParameters(services map[string]*ServiceSpec) error {
	var badParamKeys []string
	seenBadKey := map[string]bool{}
	recordBadKey := func(k string) {
		// Only echo an environment identifier, never arbitrary manifest text.
		if !agentproto.IsScriptIdentifier(k) {
			k = "格式无效的参数键"
		}
		if !seenBadKey[k] {
			seenBadKey[k] = true
			badParamKeys = append(badParamKeys, k)
		}
	}
	// 环境和不同服务可各自定义同名参数。先核对归属，再用于模板和脚本。
	type paramKey struct{ service, key string }
	defined := make(map[paramKey]string, len(m.Parameters))
	for i := range m.Parameters {
		p := &m.Parameters[i]
		p.Key = strings.TrimSpace(p.Key)
		if IsPlatformScriptParam(p.Key) || !agentproto.ValidScriptParamName(p.Key) {
			recordBadKey(p.Key)
			continue
		}
		p.Scope = strings.TrimSpace(p.Scope)
		p.Service = strings.TrimSpace(p.Service)
		p.Type = strings.ToLower(strings.TrimSpace(p.Type))
		switch p.Scope {
		case "environment":
			if p.Service != "" {
				return httpx.Rejection("环境参数 " + p.Key + " 不能指定服务")
			}
		case "service":
			if services[p.Service] == nil {
				return httpx.Rejection("参数 " + p.Key + " 需要指定清单中的服务")
			}
		default:
			return httpx.Rejection("参数 " + p.Key + " 的 scope 只能是 environment 或 service")
		}
		p.TargetKind = strings.TrimSpace(p.TargetKind)
		if p.TargetKind != "" && (p.Scope != "service" || services[p.Service].DeployMode != "dual" || p.TargetKind != "host" && p.TargetKind != "container") {
			return httpx.Rejection("参数 " + p.Key + " 仅双模式服务可指定 targetKind 为 host 或 container")
		}
		if issue := p.ValueIssue(p.DefaultValue); issue != "" {
			return httpx.Rejection("参数 " + p.Key + " " + issue)
		}
		id := paramKey{p.Service, p.Key}
		if _, exists := defined[id]; exists {
			return httpx.Rejection("参数 " + p.Key + " 在同一范围内重复定义")
		}
		defined[id] = p.TargetKind
	}
	for i := range m.Scripts {
		for j := range m.Scripts[i].Params {
			m.Scripts[i].Params[j] = strings.TrimSpace(m.Scripts[i].Params[j])
			if key := m.Scripts[i].Params[j]; defined[paramKey{m.Scripts[i].Service, key}] == "container" {
				return httpx.Rejection("主机脚本不能引用容器专用参数 " + key)
			}
			if !agentproto.ValidScriptParamName(m.Scripts[i].Params[j]) {
				recordBadKey(m.Scripts[i].Params[j])
			}
		}
	}
	if len(badParamKeys) > 0 {
		return httpx.Rejection("清单参数键不能作为环境变量名或属于保留键：" + strings.Join(badParamKeys, "、"))
	}
	return nil
}

// 每个版本只建立一次索引。同一主机服务的制品平铺到一个目录，保留文件名而不保留上层路径。
type DeploymentIndex struct {
	Services  map[string]*ServiceSpec
	Filenames map[string]string
}

func IndexDeployment(services []ServiceSpec, artifacts []ArtifactEntry) (DeploymentIndex, error) {
	files := make(map[string]string, len(artifacts))
	for i := range artifacts {
		a := &artifacts[i]
		if _, dup := files[a.ID]; dup {
			return DeploymentIndex{}, fmt.Errorf("artifactory 存在重复 id: %s", a.ID)
		}
		files[a.ID] = path.Base(a.Path)
	}
	byService := make(map[string]*ServiceSpec, len(services))
	for i := range services {
		svc := &services[i]
		byService[svc.Name] = svc
		stages := svc.Supports("host")
		seen := make(map[string]bool, len(svc.ArtifactRefs))
		for _, ref := range svc.ArtifactRefs {
			filename, ok := files[ref]
			if !ok || ref == "" {
				return DeploymentIndex{}, fmt.Errorf("服务 %s 引用了不存在的制品 %s", svc.Name, ref)
			}
			key := ref
			if stages {
				if filename == "." || filename == "/" || filename != strings.TrimSpace(filename) {
					return DeploymentIndex{}, fmt.Errorf("服务 %s 的制品 %s 文件名无效", svc.Name, ref)
				}
				key = filename
			}
			if seen[key] {
				return DeploymentIndex{}, fmt.Errorf("服务 %s 的制品重复引用或下发文件名冲突：%s", svc.Name, key)
			}
			seen[key] = true
		}
	}
	return DeploymentIndex{byService, files}, nil
}

func manifestScriptAction(raw string) string {
	switch a := strings.ToLower(strings.TrimSpace(raw)); a {
	case "":
		return "install"
	case "install", "upgrade", "rollback", "uninstall":
		return a
	default:
		return ""
	}
}

// PlanScriptAction 是脚本收到的业务动作。升级和回滚借用安装脚本时仍传原动作。
func PlanScriptAction(action string) string {
	switch action {
	case "scale_out":
		return "install"
	case "remove":
		return "uninstall"
	case "install", "upgrade", "rollback":
		return action
	default:
		return ""
	}
}

// ScriptForPlan 只读已就绪版本。versionBatch.scripts 按服务名字节序加载，
// 忽略模板准备步骤。只有升级和回滚允许借用安装脚本。
func (pv ProductVersion) ScriptForPlan(service, action string) *ScriptEntry {
	want := PlanScriptAction(action)
	if want == "" || service == "" {
		return nil
	}
	scripts := pv.Scripts
	start := sort.Search(len(scripts), func(i int) bool { return scripts[i].Service >= service })
	var install *ScriptEntry
	for i := start; i < len(scripts) && scripts[i].Service == service; i++ {
		sc := &scripts[i]
		if sc.Action == want {
			return sc
		}
		if sc.Action == "install" && (want == "upgrade" || want == "rollback") {
			install = sc
		}
	}
	return install
}

func (svc ServiceSpec) CheckDeployment(hasInstall bool) error {
	if svc.DeployTimeoutSeconds < 0 || int64(svc.DeployTimeoutSeconds) > math.MaxInt32 {
		return fmt.Errorf("服务 %s 的 deployTimeoutSeconds 超出范围", svc.Name)
	}
	var fields httpx.FieldErrors
	svc.FailurePolicy.StepPolicy().CheckFields(fields.Add)
	if fields.Any() {
		f := fields.List()[0]
		return fmt.Errorf("服务 %s 的 failurePolicy.%s 无效，%s", svc.Name, strings.TrimPrefix(f.Field, "policy."), f.Message)
	}
	switch svc.DeployMode {
	case "none":
		return nil
	case "host", "database", "container", "dual":
	default:
		return fmt.Errorf("服务 %s 的部署方式 %q 无效", svc.Name, svc.DeployMode)
	}
	if svc.Supports("container") != (svc.ContainerManifest != "") {
		return fmt.Errorf("服务 %s 的部署方式与容器清单不匹配，请核对 containerManifest", svc.Name)
	}
	if svc.Supports("database") != (svc.SQLFile != "") {
		return fmt.Errorf("服务 %s 的部署方式与 SQL 文件不匹配，请为数据库单独声明服务", svc.Name)
	}
	if svc.Supports("database") && svc.DeployTimeoutSeconds > 86400 {
		return fmt.Errorf("服务 %s 的数据库脚本超时不能超过 86400 秒", svc.Name)
	}
	if svc.Supports("host") {
		if !hasInstall {
			return fmt.Errorf("服务 %s 没有可执行的部署方式，请提供安装脚本或产品模板", svc.Name)
		}
		if svc.DeployTimeoutSeconds > agentproto.MaxOperationTimeoutSeconds {
			return fmt.Errorf("服务 %s 的节点作业超时不能超过 %d 秒", svc.Name, agentproto.MaxOperationTimeoutSeconds)
		}
	}
	return nil
}

// TargetKind 把产品支持的交付物与当前环境的选择合成一个目标。双模式默认选主机。
func (svc ServiceSpec) TargetKind(choice string) string {
	switch svc.DeployMode {
	case "none":
		return "external"
	case "dual":
		if choice == "container" {
			return "container"
		}
		return "host"
	default:
		return svc.DeployMode
	}
}

func (svc ServiceSpec) Supports(kind string) bool { return svc.TargetKind(kind) == kind }

// RegisteredName distinguishes name-only D26 entries from existing B15
// parameter declarations. Never silently replace a parameter-bound target.
func (c ConnectionSpec) RegisteredName() string {
	if c.URLParam != "" {
		return ""
	}
	return c.Name
}

// ResolveServiceConnection 只使用服务点名的连接。
func ResolveServiceConnection(pv ProductVersion, svc ServiceSpec) (ConnectionSpec, bool) {
	name := strings.TrimSpace(svc.Connection)
	for _, c := range pv.Connections {
		if c.Name == name && name != "" {
			return c, true
		}
	}
	return ConnectionSpec{}, false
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

// Only the owning import can publish this directory. On failure the owner
// removes the entire stage, including any interrupted file.
func (a *ArtifactEntry) copyVerified(src, stage *os.Root, name string, buf []byte) error {
	rel := filepath.FromSlash(strings.TrimPrefix(a.Path, "/"))
	f, err := src.Open(rel)
	if err != nil {
		return fmt.Errorf("读取源制品 %s 失败: %w", a.Path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("源制品 %s 不是常规文件", a.Path)
	}
	if info.Size() > 10<<30 {
		return httpx.Rejection(fmt.Sprintf("制品 %s 大小超过单个制品的 10 GiB 上限", a.ID))
	}

	out, err := stage.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, copyErr := io.CopyBuffer(io.MultiWriter(out, hash), io.LimitReader(f, info.Size()+1), buf)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n != info.Size() {
		return fmt.Errorf("制品 %s 搬运时大小发生变化", a.Path)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != a.ChecksumSHA256 {
		return fmt.Errorf("制品 %s SHA-256 校验失败（期望 %s，实际 %s）", a.Path, a.ChecksumSHA256, got)
	}
	a.Size, a.Transferred = n, true
	return nil
}

// ParseContainerManifest 检查代入参数前的结构，原文件与摘要始终按未代入的内容保存。
func ParseContainerManifest(raw string) ([]map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("容器清单内容不能为空")
	}
	return kubeyaml.Parse([]byte(ParamPlaceholder.ReplaceAllString(raw, "hiops-param-placeholder")))
}
