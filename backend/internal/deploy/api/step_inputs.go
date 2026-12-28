package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
)

// These types define the editor inputs. Registry metadata is reflected from
// these exact declarations. SQL keeps the parser used by database dispatch.
type scriptInput struct {
	ID      string            `json:"scriptId" choice:"source"`
	Content string            `json:"scriptContent" choice:"source"`
	Type    string            `json:"scriptType"`
	Digest  string            `json:"scriptDigest"`
	Name    string            `json:"scriptName"`
	User    string            `json:"execUser" required:"true"`
	Hosts   any               `json:"hosts" required:"true" field:"hosts"`
	Params  map[string]string `json:"params" field:"stringMap"`
}

type fileInput struct {
	RepositoryFileID     string `json:"repositoryFileId" choice:"source" required:"true"`
	RepositoryFileSHA256 string `json:"repositoryFileSha256" choice:"source" required:"true"`
	TargetPath           string `json:"targetPath" required:"true"`
	ExecUser             string `json:"execUser" required:"true"`
	Hosts                any    `json:"hosts" required:"true" field:"hosts"`
	User                 string `json:"user"`
	Group                string `json:"group"`
	Mode                 int    `json:"mode"`
}

type startInput struct{}

type sleepInput struct {
	Seconds int `json:"seconds"`
	Millis  int `json:"millis"`
}

// containerDeployInput defines the template-editable inputs read by
// ContainerDeployExecutor. Delivery-workflow internal fields and disallowed
// inline fields stay out of templates; envId remains accepted for admission.
type containerDeployInput struct {
	ServiceName           string            `json:"serviceName" required:"true"`
	ManifestRevisionID    string            `json:"manifestRevisionId" required:"true"`
	Namespace             string            `json:"namespace"`
	Replicas              int               `json:"replicas"`
	Spec                  map[string]string `json:"spec" field:"stringMap"`
	RegistryHost          string            `json:"registryHost"`
	RolloutTimeoutSeconds int               `json:"rolloutTimeoutSeconds"`
}

type inputField struct {
	Fields            []hoststep.Field `json:"fields,omitempty"`
	Key               string           `json:"key"`
	Type              string           `json:"type"`
	Required          bool             `json:"required"`
	Choice            string           `json:"choice,omitempty"`
	RequiredFor       []string         `json:"requiredFor,omitempty"`
	UnavailableReason string           `json:"unavailableReason,omitempty"`
}

type stepTypeView struct {
	execution.ExecutorDescriptor
	InputFields *[]inputField `json:"inputFields,omitempty"`
}

func stepFields(typ string) []inputField {
	if fields := hoststep.Fields(typ); fields != nil {
		out := make([]inputField, len(fields))
		for i, f := range fields {
			out[i] = inputField{Key: f.Key, Type: f.Type, Required: f.Required, Fields: f.Fields}
		}
		return out
	}
	var schema reflect.Type
	switch typ {
	case execution.APICallType:
		schema = reflect.TypeFor[apicall.StepInput]()
	case "script":
		schema = reflect.TypeFor[scriptInput]()
	case "sendFile":
		schema = reflect.TypeFor[fileInput]()
	case "sqlTool":
		schema = reflect.TypeFor[step.DatabaseScript]()
	case "startStep":
		schema = reflect.TypeFor[startInput]()
	case "sleepStep":
		schema = reflect.TypeFor[sleepInput]()
	case "containerDeploy":
		schema = reflect.TypeFor[containerDeployInput]()
	default:
		return nil
	}
	out := make([]inputField, 0, schema.NumField())
	for i := 0; i < schema.NumField(); i++ {
		f := schema.Field(i)
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || key == "" || key == "authMigrationStatus" || key == "outParam" {
			continue
		}
		kind := f.Tag.Get("field")
		if kind == "" {
			switch f.Type.Kind() {
			case reflect.Bool:
				kind = "boolean"
			case reflect.Int:
				kind = "integer"
			case reflect.Slice:
				kind = "array"
			default:
				kind = "string"
			}
		}
		item := inputField{Key: key, Type: kind, Required: f.Tag.Get("required") == "true", Choice: f.Tag.Get("choice")}
		if raw := f.Tag.Get("requiredFor"); raw != "" {
			item.RequiredFor = strings.Split(raw, ",")
		}
		out = append(out, item)
	}
	return out
}

func stepLibrary(items []execution.ExecutorDescriptor) []stepTypeView {
	out := make([]stepTypeView, 0, len(items))
	for _, d := range items {
		v := stepTypeView{ExecutorDescriptor: d}
		if fields := stepFields(d.Type); fields != nil {
			v.InputFields = &fields
		}
		out = append(out, v)
	}
	return out
}

type stepErrors struct {
	fields      *httpx.FieldErrors
	st          *TemplateStep
	path, label string
}

func atStep(fields *httpx.FieldErrors, st *TemplateStep, member, index int) stepErrors {
	path, label := fmt.Sprintf("steps[%d]", index), fmt.Sprintf("第 %d 步", index+1)
	if member > 0 {
		path = fmt.Sprintf("members[%d].%s", member-1, path)
		label = fmt.Sprintf("运行组第 %d 个成员的%s", member, label)
	}
	return stepErrors{fields, st, path, label}
}

func (e stepErrors) add(k, msg string) {
	e.fields.Add(e.path+"."+k, e.label+" "+msg)
}
func (e stepErrors) config(k, msg string) { e.add(e.st.property(k), msg) }

func (e stepErrors) common() {
	st := e.st
	for _, f := range st.inputErrors {
		e.add(f.Field, f.Message)
	}
	if st.Type == "sendFile" || st.Type == "script" {
		e.checkHostFields()
	} else if repositorySource(st.Config) {
		e.config("repositoryFileId", "仓库文件只能用于文件分发步骤")
	}
	p := st.Policy
	if p.TimeoutSeconds < 0 || p.TimeoutSeconds > 604800 {
		e.add("policy.timeoutSeconds", "超时时间须为 1 至 604800 秒")
	}
	if p.OnFailure != "" && p.OnFailure != execution.OnFailureFail && p.OnFailure != execution.OnFailureContinue {
		e.add("policy.onFailure", "失败策略须为 fail 或 continue")
	}
	if hoststep.Fields(st.Type) != nil || st.Type == "script" || st.Type == "sendFile" || st.Type == "sqlTool" {
		if strings.TrimSpace(st.Name) == "" && strings.TrimSpace(st.Key) == "" {
			key := "name"
			if st.flat {
				key = "stepName"
			}
			e.add(key, "请填写步骤显示名")
		}
	}
}

// Inspect one property at a time. Decoding a whole object into a struct
// accepts case-insensitive matches and returns only the first type error.
func (e stepErrors) decode(out any) bool {
	st := e.st
	v := reflect.ValueOf(out).Elem()
	valid := true
	for i, f := range stepFields(st.Type) {
		value, exists := st.Config[f.Key]
		if !exists {
			continue
		}
		b, err := json.Marshal(value)
		if value == nil || err != nil || json.Unmarshal(b, v.Field(i).Addr().Interface()) != nil {
			e.config(f.Key, "请检查字段类型，预期为 "+f.Type)
			valid = false
		}
	}
	return valid
}

var (
	k8sNamespaceRegex     = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$`)
	k8sQuantityRegex      = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?(?:[numkMGTPE]|Ki|Mi|Gi|Ti|Pi|Ei)?$`)
	startAssignmentRegex  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:password|passwd|passphrase|secret|access_?key|secret_?key|private_?key|token|authorization|connection_?url|dsn|sslkey|username)["']?\s*[:=]|-----BEGIN [A-Z ]*PRIVATE KEY-----|(?:postgres|postgresql|mysql)://`)
	startSecretValueRegex = regexp.MustCompile(`(?i)(?:postgres|postgresql|mysql|mongodb|redis)://|-----BEGIN [A-Z ]*PRIVATE KEY-----|\bbearer\s+[a-z0-9._~+/-]{8,}`)
)

func sortedConfigKeys(cfg map[string]any) []string {
	keys := make([]string, 0, len(cfg))
	for k := range cfg {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func splitStartKeyWords(k string) []string {
	var words []string
	var cur []rune
	runes := []rune(k)
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	for i, r := range runes {
		isLower := r >= 'a' && r <= 'z'
		isUpper := r >= 'A' && r <= 'Z'
		isDigit := r >= '0' && r <= '9'
		if !isLower && !isUpper && !isDigit {
			flush()
			continue
		}
		if isUpper && len(cur) > 0 {
			prev := runes[i-1]
			prevLowerOrDigit := (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9')
			nextLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
			if prevLowerOrDigit || nextLower {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

func isDangerousStartSecretKey(k string) bool {
	words := splitStartKeyWords(k)
	for _, w := range words {
		switch w {
		case "password", "passwd", "pwd", "passphrase",
			"secret", "token", "authorization",
			"credential", "credentials", "creds",
			"dsn", "kubeconfig":
			return true
		}
	}
	norm := strings.Join(words, "")
	switch norm {
	case "auth", "params", "paramsnapshotid", "manifestyaml", "containermanifest":
		return true
	}
	for _, sub := range []string{
		"password", "passwd", "passphrase", "kubeconfig",
		"privatekey", "sshkey", "sslkey", "tlskey", "accesskey", "secretkey",
		"connectionurl", "connurl", "databaseurl", "dburl", "jdbcurl",
		"manifestyaml", "containermanifest",
	} {
		if strings.Contains(norm, sub) {
			return true
		}
	}
	return false
}

func hasDangerousStartSecretValue(v any, depth int) bool {
	if depth > 32 {
		return true
	}
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if isDangerousStartSecretKey(k) || hasDangerousStartSecretValue(val, depth+1) {
				return true
			}
		}
	case []any:
		for _, elem := range x {
			if hasDangerousStartSecretValue(elem, depth+1) {
				return true
			}
		}
	case string:
		if startAssignmentRegex.MatchString(x) || startSecretValueRegex.MatchString(x) {
			return true
		}
	}
	return false
}

func isDangerousStartActionKey(k string) bool {
	switch strings.Join(splitStartKeyWords(k), "") {
	case "command", "cmd",
		"script", "scriptcontent", "scriptid", "scriptdigest", "scripttype", "scriptname",
		"execuser", "executeuser",
		"hosts", "hostinfos",
		"filepath", "sourcepath", "kittingfile", "targetpath", "fileparams",
		"sql", "sqlcontent", "sqlfile", "connectionref", "username", "dbhost", "dbport", "dbuser", "dbname",
		"seconds", "millis", "sleepsecond", "sleepseconds", "startamid", "startname", "amname",
		"servicename", "manifestrevisionid", "namespace", "replicas", "registryhost", "rollouttimeoutseconds",
		"managedbyworkflow", "expectedrenderdigest",
		"apiurl", "webhookurl", "callbackurl",
		"configs", "confid", "configid",
		"yamlstring":
		return true
	}
	return false
}

// startStepInput keeps harmless legacy extension fields (such as kept=false or
// extension=false) on template round-trips, rejects known dangerous secret,
// inline-manifest, or misleading executable fields without echoing values, and
// always projects an empty JSON object "{}" to the startStep executor.
func startStepInput(e stepErrors) json.RawMessage {
	for _, k := range sortedConfigKeys(e.st.Config) {
		if reservedStepKey(k) {
			continue
		}
		if isDangerousStartSecretKey(k) || hasDangerousStartSecretValue(e.st.Config[k], 0) {
			e.config(k, "流程起止控制步骤不能包含敏感、凭据或内联清单字段")
			continue
		}
		if !e.st.Disable && isDangerousStartActionKey(k) {
			e.config(k, "流程起止控制步骤不执行该配置字段，请改用对应步骤类型或移除")
		}
	}
	return json.RawMessage("{}")
}

func sleepStepInput(e stepErrors) json.RawMessage {
	var in sleepInput
	e.decode(&in)
	for _, k := range sortedConfigKeys(e.st.Config) {
		if k == "seconds" || k == "millis" || reservedStepKey(k) {
			continue
		}
		if k == "sleepSecond" {
			if _, dup := e.st.Config["seconds"]; dup {
				continue
			}
		}
		e.config(k, "延时等待步骤仅支持 seconds 和 millis，请移除不支持的字段")
	}
	if in.Seconds < 0 || in.Seconds > 86400 {
		e.config("seconds", "延时秒数须为 0 至 86400 的整数")
	}
	if in.Millis < 0 || in.Millis > 86400000 {
		e.config("millis", "延时毫秒数须为 0 至 86400000 的整数")
	}
	if in.Seconds >= 0 && in.Seconds <= 86400 && in.Millis >= 0 && in.Millis <= 86400000 &&
		int64(in.Seconds)*1000+int64(in.Millis) > 86400000 {
		e.config("millis", "总延时不能超过 86400 秒")
	}
	out := map[string]any{}
	if in.Seconds > 0 {
		out["seconds"] = in.Seconds
	}
	if in.Millis > 0 {
		out["millis"] = in.Millis
	}
	raw, _ := json.Marshal(out)
	return raw
}

func validRegistryHost(raw string) bool {
	if raw == "" || len(raw) > 255 || strings.TrimSpace(raw) != raw {
		return false
	}
	if strings.Contains(raw, "://") || strings.ContainsAny(raw, "@\\?# \t\r\n\x00") {
		return false
	}
	if strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") {
		return false
	}
	parts := strings.Split(raw, "/")
	for i, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		if i == 0 {
			if host, port, hasPort := strings.Cut(seg, ":"); hasPort {
				if host == "" || strings.Contains(port, ":") {
					return false
				}
				n, err := strconv.Atoi(port)
				if err != nil || n < 1 || n > 65535 {
					return false
				}
			}
		}
	}
	return true
}

func containerStepInput(e stepErrors, run bool) json.RawMessage {
	for _, k := range []string{"manifestYaml", "containerManifest"} {
		if _, exists := e.st.Config[k]; exists {
			e.config(k, "容器部署不接受内联清单 YAML，请先保存容器清单修订并通过 manifestRevisionId 引用")
		}
	}
	if _, exists := e.st.Config["params"]; exists {
		e.config("params", "容器部署不允许在步骤中填写明文 params")
	}
	if e.st.Disable {
		return nil
	}
	var in containerDeployInput
	e.decode(&in)
	for _, k := range sortedConfigKeys(e.st.Config) {
		if reservedStepKey(k) {
			continue
		}
		switch k {
		case "serviceName", "manifestRevisionId", "namespace", "replicas", "spec", "registryHost", "rolloutTimeoutSeconds",
			"manifestYaml", "containerManifest", "params":
			continue
		case "envId":
			v, ok := e.st.Config[k].(string)
			if !ok {
				if !run {
					e.config("envId", "请检查字段类型，预期为 string")
				}
			} else if utf8.RuneCountInString(v) > 128 || strings.ContainsAny(v, "\r\n\x00") {
				if !run {
					e.config("envId", "容器部署环境标识无效")
				}
			}
		case "paramSnapshotId", "managedByWorkflow", "expectedRenderDigest", "versionId", "version", "product":
			e.config(k, "该字段仅由发布编排流程内部使用，模板步骤不能设置")
		default:
			e.config(k, "容器部署步骤不支持该配置字段")
		}
	}
	if raw, exists := e.st.Config["serviceName"]; !exists {
		e.config("serviceName", "请填写容器服务名称")
	} else if s, ok := raw.(string); ok {
		if strings.TrimSpace(s) == "" {
			e.config("serviceName", "请填写容器服务名称")
		} else if strings.TrimSpace(s) != s || utf8.RuneCountInString(s) > 128 || strings.ContainsAny(s, "\r\n\x00/") {
			e.config("serviceName", "容器服务名称不能含首尾空格、斜杠或控制字符，且最长 128 字")
		}
	}
	if raw, exists := e.st.Config["manifestRevisionId"]; !exists {
		e.config("manifestRevisionId", "请选择容器清单修订编号")
	} else if s, ok := raw.(string); ok {
		if strings.TrimSpace(s) == "" {
			e.config("manifestRevisionId", "请选择容器清单修订编号")
		} else if strings.TrimSpace(s) != s || utf8.RuneCountInString(s) > 128 || strings.ContainsAny(s, "\r\n\x00") {
			e.config("manifestRevisionId", "容器清单修订编号不能含首尾空格或控制字符，且最长 128 字")
		}
	}
	if in.Namespace != "" && !k8sNamespaceRegex.MatchString(in.Namespace) {
		e.config("namespace", "命名空间须为 1 至 63 位小写字母、数字或连字符")
	}
	if in.Replicas < 0 || in.Replicas > 10000 {
		e.config("replicas", "副本数须为 0 至 10000 的整数")
	}
	if in.RolloutTimeoutSeconds < 0 || in.RolloutTimeoutSeconds > 86400 {
		e.config("rolloutTimeoutSeconds", "滚动超时须为 0 至 86400 秒的整数")
	}
	if in.RegistryHost != "" && !validRegistryHost(in.RegistryHost) {
		e.config("registryHost", "镜像仓库地址不能含协议头、凭据、空格或路径穿越，且最长 255 字")
	}
	if raw, ok := e.st.Config["spec"].(map[string]any); ok {
		for _, k := range sortedConfigKeys(raw) {
			switch k {
			case "cpu", "memory", "cpuLimit", "memoryLimit":
				val, isStr := raw[k].(string)
				if !isStr {
					e.config("spec."+k, "容器规格值须为文本")
				} else if len(val) > 32 || !k8sQuantityRegex.MatchString(val) {
					e.config("spec."+k, "容器规格值格式无效")
				}
			default:
				e.config("spec."+k, "容器规格仅支持 cpu、memory、cpuLimit、memoryLimit")
			}
		}
	}
	out := map[string]any{
		"serviceName":        in.ServiceName,
		"manifestRevisionId": in.ManifestRevisionID,
	}
	if envID, ok := e.st.Config["envId"].(string); ok && strings.TrimSpace(envID) != "" {
		out["envId"] = strings.TrimSpace(envID)
	}
	if in.Namespace != "" {
		out["namespace"] = in.Namespace
	}
	if in.Replicas > 0 {
		out["replicas"] = in.Replicas
	}
	if len(in.Spec) > 0 {
		out["spec"] = in.Spec
	}
	if in.RegistryHost != "" {
		out["registryHost"] = in.RegistryHost
	}
	if in.RolloutTimeoutSeconds > 0 {
		out["rolloutTimeoutSeconds"] = in.RolloutTimeoutSeconds
	}
	raw, _ := json.Marshal(out)
	return raw
}
