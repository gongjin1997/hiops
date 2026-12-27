package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/recordformat"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/software"
	"hiops/internal/store"
)

// The same projection runs at save time and at admission. Only the latter
// supplies parameter values and resolves the file body for the existing adapter.
type stepContext struct {
	key, tokenID    string
	env             string
	ctx             context.Context
	db              *sql.DB
	controlDB       *sql.DB
	app             string
	actor           string
	confirm         string
	sourceVersionID string
	apiParams       map[string]bool
	protected       map[string]bool
	definitions     []TemplateParam
	groupDefs       []TemplateParam
	values          map[string]string
	component       bool
	inspect         bool
	run             bool
}

// hostToken is one reference to a host parameter, optionally with the picked positions.
var hostToken = regexp.MustCompile(`\$\{([\w]+(?:\.[\w]+)?)(?:\[([0-9](?:,[0-9])*)\])?\}`)

func (c stepContext) hosts(e stepErrors, raw any) []string {
	text, provided, ok := contract.FormatHostParamValue(raw)
	if !provided || !ok {
		e.config("hosts", "请选择目标主机参数或主机列表")
		return nil
	}
	if strings.Contains(text, "${") {
		tokens := hostToken.FindAllStringSubmatch(text, -1)
		if !contract.HostParameterRegex.MatchString(text) || len(tokens) == 0 {
			e.config("hosts", "主机参数引用无效")
			return nil
		}
		var names []string
		for _, token := range tokens {
			key := token[1]
			if !c.component && !slices.ContainsFunc(c.definitions, func(p TemplateParam) bool { return p.Key == key && p.Type == ParamTypeHost }) {
				e.config("hosts", "请引用本模板声明的主机类型参数")
				return nil
			}
			if !c.run {
				continue
			}
			value := c.values[key]
			if value == "" {
				e.config("hosts", "建栈时须提供目标主机")
				return nil
			}
			rows := strings.Split(value, ",")
			if token[2] == "" {
				names = append(names, rows...)
				continue
			}
			for _, s := range strings.Split(token[2], ",") {
				idx, _ := strconv.Atoi(s)
				if idx >= len(rows) {
					e.config("hosts", "主机参数下标超出范围")
					return nil
				}
				names = append(names, rows[idx])
			}
		}
		if !c.run {
			return nil
		}
		text = strings.Join(names, ",")
	}
	parts := strings.Split(text, ",")
	names := make([]any, len(parts))
	for i, name := range parts {
		names[i] = strings.TrimSpace(name)
	}
	hosts, err := contract.ReadIACHosts(names)
	if err != nil {
		e.config("hosts", "主机列表无效或含重复主机")
	}
	return hosts
}

// wholeSeconds reads a timeout that was saved as a number or as digits.
func wholeSeconds(raw any) (int, bool) {
	var text string
	switch value := raw.(type) {
	case string:
		text = value
	case json.Number:
		text = value.String()
	case int:
		text = strconv.Itoa(value)
	case float64:
		text = strconv.FormatFloat(value, 'f', -1, 64)
	default:
		return 0, false
	}
	value, err := strconv.Atoi(text)
	return value, err == nil && !strings.HasPrefix(text, "+") && value >= 1 && value <= 604800
}

func hostOptions(e stepErrors, account string) int {
	if !contract.IACFileUserRegex.MatchString(account) {
		e.config("execUser", "请选择有效的执行账号")
	}
	seconds := e.st.Policy.TimeoutSeconds
	if raw, ok := e.st.Config["timeout"]; ok {
		n, valid := wholeSeconds(raw)
		if !valid || (seconds != 0 && n != seconds) {
			e.config("timeout", "超时须为 1 至 604800 秒且不能与执行策略冲突")
		} else {
			seconds = n
		}
	}
	return seconds
}

func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

var scriptParamRefRegex = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_.-]{0,127})\}`)

func isPlatformScriptEnvKey(key string) bool {
	switch key {
	case "HIOPS_ACTION", "HIOPS_SERVICE", "HIOPS_VERSION", "HIOPS_FROM_VERSION", "HIOPS_HOST", "HIOPS_ARTIFACT_DIR":
		return true
	}
	return false
}

type scriptParamEntry struct {
	key        string
	raw        string
	keyField   string
	valueField string
}

// Resolve declared, non-sensitive template references once for both params and
// legacy scriptParams. Plain literals stay unchanged; sensitive or nested refs are rejected.
func (c stepContext) resolveScriptParamValue(raw string) (string, bool, string) {
	if !strings.Contains(raw, "${") {
		if runconfig.HasDeploymentFunction(raw) {
			return "", false, "脚本参数仅支持引用已声明的非敏感模板参数"
		}
		if len(raw) > 2048 || strings.ContainsAny(raw, "\r\n\x00") {
			return "", true, "脚本参数名或值无效，请检查名称、换行和 2048 字节上限"
		}
		return raw, true, ""
	}
	if runconfig.HasDeploymentFunction(raw) || strings.ContainsAny(raw, "\r\n\x00") {
		return "", false, "脚本参数仅支持引用已声明的非敏感模板参数"
	}
	var badMsg string
	resolved := scriptParamRefRegex.ReplaceAllStringFunc(raw, func(tok string) string {
		if badMsg != "" {
			return ""
		}
		refKey := tok[2 : len(tok)-1]
		if c.component {
			return ""
		}
		for _, p := range c.groupDefs {
			if p.Key == refKey && (p.Sensitive || p.rawSensitiveInvalid) {
				badMsg = "脚本参数不能引用敏感模板参数"
				return ""
			}
		}
		var def *TemplateParam
		for i := range c.definitions {
			if c.definitions[i].Key == refKey {
				def = &c.definitions[i]
				break
			}
		}
		if def == nil {
			badMsg = "脚本参数引用的模板参数未声明"
			return ""
		}
		if def.Sensitive || def.rawSensitiveInvalid {
			badMsg = "脚本参数不能引用敏感模板参数"
			return ""
		}
		if def.Type != ParamTypeString && def.Type != ParamTypeBool && def.Type != ParamTypeHost {
			badMsg = "脚本参数仅支持引用文本、布尔或主机类型的非敏感参数"
			return ""
		}
		if !c.run {
			return ""
		}
		val, ok := c.values[refKey]
		if !ok || val == "" {
			badMsg = "建栈时须为脚本引用的模板参数提供有效值"
			return ""
		}
		if strings.Contains(val, "${") || runconfig.HasDeploymentFunction(val) {
			badMsg = "脚本参数值不能包含嵌套变量或表达式"
			return ""
		}
		if strings.ContainsAny(val, "\r\n\x00") {
			badMsg = "脚本参数名或值无效，请检查名称、换行和 2048 字节上限"
			return ""
		}
		return val
	})
	if badMsg != "" {
		return "", false, badMsg
	}
	if strings.Contains(resolved, "${") {
		return "", false, "脚本参数变量引用格式无效"
	}
	if !c.run {
		return raw, false, ""
	}
	if len(resolved) > 2048 || strings.ContainsAny(resolved, "\r\n\x00") {
		return "", false, "脚本参数名或值无效，请检查名称、换行和 2048 字节上限"
	}
	return resolved, true, ""
}

func (c stepContext) resolveVersionScriptExecUser(digest string) (string, error) {
	if !c.run || c.sourceVersionID == "" || digest == "" || c.controlDB == nil || c.db == nil {
		return "", nil
	}
	var inVersion bool
	if err := c.controlDB.QueryRowContext(c.ctx, `SELECT EXISTS(
 SELECT 1 FROM delivery_version_scripts s
 JOIN delivery_product_versions v ON v.id = s.version_id
 WHERE s.version_id=$1 AND v.status='ready' AND (v.scope='platform' OR v.env_id=$2)
   AND lower(s.sha256)=$3)`, c.sourceVersionID, c.env, digest).Scan(&inVersion); err != nil {
		return "", err
	}
	if !inVersion {
		return "", nil
	}
	var user string
	err := c.db.QueryRowContext(c.ctx, `SELECT coalesce(execute_user,'')
 FROM ops_scripts WHERE appid=$1 AND script_status='approved' AND lower(sha256)=$2
 ORDER BY registry_revision DESC, created_date DESC, id DESC LIMIT 1`, c.app, digest).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	user = strings.TrimSpace(user)
	if !contract.IACFileUserRegex.MatchString(user) {
		return "", nil
	}
	return user, nil
}

func (c stepContext) script(e stepErrors) (map[string]any, error) {
	var in scriptInput
	if !e.decode(&in) {
		return nil, nil
	}
	hosts := c.hosts(e, in.Hosts)
	if c.run && c.sourceVersionID != "" && strings.TrimSpace(in.User) == "" {
		cand := strings.ToLower(strings.TrimSpace(in.Digest))
		if cand == "" && strings.TrimSpace(in.Content) != "" && len(in.Content) <= 64<<10 && !strings.ContainsRune(in.Content, 0) {
			cand = agentproto.ScriptContentDigest(in.Content)
		}
		if validDigest(cand) {
			resolvedUser, err := c.resolveVersionScriptExecUser(cand)
			if err != nil {
				return nil, err
			}
			if resolvedUser != "" {
				in.User = resolvedUser
			}
		}
	}
	timeout := hostOptions(e, in.User)
	if strings.TrimSpace(in.ID) == "" && strings.TrimSpace(in.Content) == "" && in.Digest == "" {
		e.config("scriptId", "请选择已登记脚本或填写脚本内容")
	}
	if in.ID != "" && (in.Content != "" || strings.TrimSpace(in.ID) != in.ID || strings.ContainsAny(in.ID, "\r\n\x00")) {
		e.config("scriptId", "脚本选择与直接编写不能混用，请检查脚本编号")
		return nil, nil
	}
	if in.Digest != "" && !validDigest(in.Digest) {
		e.config("scriptDigest", "脚本摘要须为 SHA-256 十六进制值")
		return nil, nil
	}
	digest := strings.ToLower(in.Digest)
	typ := agentproto.CanonicalScriptType(in.Type)
	if typ != "" && typ != "shell" && typ != "python" {
		e.config("scriptType", "只支持 Shell 或 Python 脚本")
	}
	if in.Content != "" {
		if strings.TrimSpace(in.Content) == "" || len(in.Content) > 64<<10 || strings.ContainsRune(in.Content, 0) {
			e.config("scriptContent", "脚本内容不能为空或超过 64 KiB，且不能包含空字符")
		}
		sum := agentproto.ScriptContentDigest(in.Content)
		if digest != "" && digest != sum {
			e.config("scriptDigest", "脚本内容与摘要不一致")
		}
		digest = sum
		if typ == "" {
			typ = "shell"
		}
	}
	var entries []scriptParamEntry
	paramRootField := "params"
	_, hasParamsMap := e.st.Config["params"]
	if raw, ok := e.st.Config["params"].(map[string]any); ok {
		for _, k := range sortedConfigKeys(raw) {
			v, isStr := raw[k].(string)
			if !isStr {
				e.config("params", "脚本参数值须为文本")
				continue
			}
			entries = append(entries, scriptParamEntry{key: k, raw: v, keyField: "params", valueField: "params"})
		}
	}
	if raw, ok := e.st.Config["scriptParams"]; ok {
		paramRootField = "scriptParams"
		rows, ok := raw.([]any)
		if !ok || hasParamsMap {
			e.config("scriptParams", "请使用一种脚本参数格式")
		} else {
			seen := map[string]bool{}
			for i, x := range rows {
				row, _ := x.(map[string]any)
				k, _ := row["key"].(string)
				v, valid := row["value"].(string)
				keyField := fmt.Sprintf("scriptParams[%d].key", i)
				valField := fmt.Sprintf("scriptParams[%d].value", i)
				dup := seen[k]
				if dup || k == "" {
					e.config(keyField, "脚本参数名不能为空或重复")
				} else {
					seen[k] = true
				}
				if !valid {
					e.config(valField, "脚本参数值须为文本")
				}
				if k != "" && !dup && valid {
					entries = append(entries, scriptParamEntry{key: k, raw: v, keyField: keyField, valueField: valField})
				}
			}
		}
	}
	if len(entries) > 64 {
		e.config(paramRootField, "脚本参数不能超过 64 个")
	}
	var resolvedParams map[string]string
	concreteParams := map[string]bool{}
	seenKeys := make(map[string]bool, len(entries))
	if len(entries) > 0 {
		resolvedParams = make(map[string]string, len(entries))
	}
	for _, entry := range entries {
		seenKeys[entry.key] = true
		if !agentproto.ValidScriptParamName(entry.key) {
			e.config(entry.keyField, "脚本参数名或值无效，请检查名称、换行和 2048 字节上限")
			continue
		}
		val, concrete, msg := c.resolveScriptParamValue(entry.raw)
		if msg != "" {
			e.config(entry.valueField, msg)
			continue
		}
		resolvedParams[entry.key] = val
		concreteParams[entry.key] = concrete
	}
	in.Params = resolvedParams
	// A selector pins the registered digest. Re-read at admission, without
	// exposing script source in a lookup response or trusting a client digest.
	if !c.inspect && (in.ID != "" || (c.run && digest != "")) {
		var id, name, kind, user, registered string
		var rules []byte
		err := c.db.QueryRowContext(c.ctx, `SELECT id,script_name,coalesce(type,'shell'),coalesce(execute_user,''),lower(sha256),coalesce(param_rules,'{}'::jsonb)
 FROM ops_scripts WHERE appid=$1 AND script_status='approved' AND lower(sha256)=
 CASE WHEN $2='' THEN $3 ELSE (SELECT lower(sha256) FROM ops_scripts WHERE appid=$1 AND id=$2 AND script_status='approved') END
 ORDER BY registry_revision DESC,created_date DESC,id DESC LIMIT 1`, c.app, in.ID, digest).Scan(&id, &name, &kind, &user, &registered, &rules)
		if errors.Is(err, sql.ErrNoRows) {
			key := "scriptId"
			if in.ID == "" {
				key = "scriptContent"
				if in.Content == "" {
					key = "scriptDigest"
				}
			}
			e.config(key, "该脚本未在当前环境登记或已失效，请重新选择")
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		// The adapter looks up the latest row for a digest. Reject an ambiguous
		// selection rather than silently using another registration's account.
		if in.ID != "" && in.ID != id {
			e.config("scriptId", "该摘要对应的当前登记已变化，请重新选择脚本")
			return nil, nil
		}
		if !validDigest(registered) || (digest != "" && registered != digest) {
			e.config("scriptDigest", "登记版本已变化，请重新选择脚本")
			return nil, nil
		}
		kind = agentproto.CanonicalScriptType(kind)
		if (kind != "shell" && kind != "python") || (typ != "" && typ != kind) {
			e.config("scriptType", "脚本语言须与已登记脚本一致")
		}
		if strings.TrimSpace(user) != "" && user != in.User {
			e.config("execUser", "执行账号与脚本登记不一致")
		}
		var allowed map[string]string
		if json.Unmarshal(rules, &allowed) != nil {
			e.config(paramRootField, "登记的参数规则无效")
			return nil, nil
		}
		for _, entry := range entries {
			expr, ok := allowed[entry.key]
			if !ok {
				e.config(entry.keyField, "参数未在脚本中登记，请核对参数名")
				continue
			}
			if len(expr) == 0 || len(expr) > 256 {
				e.config(entry.valueField, "登记的参数规则无效")
				continue
			}
			re, rerr := regexp.Compile("^(?:" + expr + ")$")
			if rerr != nil {
				e.config(entry.valueField, "登记的参数规则无效")
				continue
			}
			if concreteParams[entry.key] && !re.MatchString(resolvedParams[entry.key]) {
				e.config(entry.valueField, "参数值不符合已登记格式")
			}
		}
		if c.run {
			for _, k := range slices.Sorted(maps.Keys(allowed)) {
				if seenKeys[k] || isPlatformScriptEnvKey(k) {
					continue
				}
				expr := allowed[k]
				if len(expr) == 0 || len(expr) > 256 {
					e.config(paramRootField, "登记的参数规则无效")
					break
				}
				re, rerr := regexp.Compile("^(?:" + expr + ")$")
				if rerr != nil || !re.MatchString("") {
					e.config(paramRootField, "缺少脚本已登记的必填参数")
					break
				}
			}
		}
		digest, typ, in.Name = registered, kind, name
		if !c.run && in.ID != "" {
			e.st.Config["scriptDigest"] = registered
		}
	}
	return map[string]any{"hosts": hosts, "scriptName": in.Name, "scriptType": typ, "scriptDigest": digest, "executeUser": in.User, "params": in.Params, "timeout": timeout}, nil
}

const missingKitContext = "当前模板执行入口没有工程齐套目录，不能解析此文件"

func (c stepContext) file(e stepErrors) (map[string]any, error) {
	var in fileInput
	if !e.decode(&in) {
		return nil, nil
	}
	hosts := c.hosts(e, in.Hosts)
	timeout := hostOptions(e, in.ExecUser)
	if c.run {
		in.TargetPath = modelfile.ModelFileContextField(in.TargetPath, c.actor, c.app)
		in.FilePath = modelfile.ModelFileContextField(in.FilePath, c.actor, c.app)
	}
	if !agentproto.ValidOperationPath(in.TargetPath) || utf8.RuneCountInString(in.TargetPath) > 512 || strings.TrimSpace(in.TargetPath) != in.TargetPath {
		e.config("targetPath", "请填写规范的绝对文件路径，不能包含上级目录或超过 512 字")
	}
	if in.User != "" && !contract.IACFileUserRegex.MatchString(in.User) {
		e.config("user", "文件属主无效")
	}
	if in.Group != "" && !contract.IACFileUserRegex.MatchString(in.Group) {
		e.config("group", "文件属组无效")
	}
	if in.Mode < 0 || in.Mode > 0777 {
		e.config("mode", "文件权限须为 0 至 0777 范围内的整数")
	}
	if repositorySource(e.st.Config) {
		if !c.run {
			return nil, nil
		}
		if c.component || e.st.SourceComponent != nil {
			e.config("repositoryFileId", "组件步骤不支持仓库来源")
			return nil, nil
		}
		if !validRepositoryPair(e) {
			return nil, nil
		}
		text, err := c.repositoryText(in)
		if errors.Is(err, sql.ErrNoRows) {
			e.config("repositoryFileId", invalidRepositoryFile)
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return fileStepInput(in, hosts, timeout, string(text)), nil
	}
	raw, inline := e.st.Config["content"]
	content, isString := raw.(string)
	if inline && !e.st.flat && e.st.aliases["targetPath"] != "path" {
		e.config("content", "请选择文件来源，不要把正文写进表单")
	}
	if inline && (!isString || content == "" || len(content) > contract.MaxArchive || strings.ContainsRune(content, 0)) {
		e.config("content", "旧版分发内容须为有界文本")
	}
	choices := 0
	for _, present := range []bool{in.FilePath != "", in.KittingFile != "", inline} {
		if present {
			choices++
		}
	}
	// An imported kit can keep the original kittingFile alongside the
	// materialized filePath. Never reinterpret that metadata as a second file.
	materialized := in.FilePath != "" && in.KittingFile != "" && (e.st.flat || e.st.aliases["hosts"] == "hostInfos")
	if materialized {
		choices--
	}
	if choices != 1 {
		e.config("filePath", "请选择唯一的分发文件来源")
		return nil, nil
	}
	if in.FilePath != "" && (strings.TrimSpace(in.FilePath) != in.FilePath || len(in.FilePath) > 4096 || strings.ContainsAny(in.FilePath, "\r\n\x00\\") || sqlstep.HasParentPathSegment(in.FilePath)) {
		e.config("filePath", "文件来源标识无效")
		return nil, nil
	}
	if in.KittingFile != "" && !materialized {
		if !validKitPath(in.KittingFile) {
			e.config("kittingFile", "请选择齐套目录内的相对文件路径")
		} else if c.run {
			e.config("kittingFile", missingKitContext)
		}
		return nil, nil
	}
	if c.run && in.FilePath != "" {
		var data []byte
		var digest string
		err := c.db.QueryRowContext(c.ctx, `SELECT body,digest FROM software_artifacts WHERE id=$1 AND app_id=$2 AND project_id=$2
 AND artifact_type='template_attachment' AND storage_kind='inline' AND body IS NOT NULL AND octet_length(body)<=$3`, in.FilePath, c.app, contract.MaxArchive).Scan(&data, &digest)
		if errors.Is(err, sql.ErrNoRows) {
			e.config("filePath", "当前环境未找到可分发的模板附件")
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		content = string(data)
		if !utf8.Valid(data) || strings.ContainsRune(content, 0) || agentproto.ScriptContentDigest(content) != strings.ToLower(digest) {
			e.config("filePath", "当前通道只能分发摘要一致的文本附件")
			return nil, nil
		}
	}
	return fileStepInput(in, hosts, timeout, content), nil
}

func fileStepInput(in fileInput, hosts []string, timeout int, content string) map[string]any {
	return map[string]any{"hosts": hosts, "path": in.TargetPath, "content": content, "execUser": in.ExecUser, "user": in.User, "group": in.Group, "mode": in.Mode, "timeout": timeout}
}

func validKitPath(p string) bool {
	return strings.TrimSpace(p) == p && !strings.ContainsAny(p, "\\:\r\n\x00?#") && utf8.RuneCountInString(p) <= 512 && agentproto.ValidOperationPath("/"+p)
}

const attachmentCandidatesPath = "/environments/{project}/deploy/template-attachments/candidates"

type TemplateAttachmentCandidate struct {
	ID        string `json:"id" label:"附件编号" required:"true" desc:"分发步骤保存为 filePath"`
	Name      string `json:"name" label:"文件名" required:"true"`
	SHA256    string `json:"sha256" label:"文本内容摘要" required:"true" pattern:"^[a-f0-9]{64}$"`
	SizeBytes int64  `json:"sizeBytes" label:"实际字节数" required:"true" minimum:"0" maximum:"33554432"`
}

type TemplateAttachmentCandidates struct {
	Items      []TemplateAttachmentCandidate `json:"items" label:"可用模板附件" required:"true"`
	NextCursor string                        `json:"nextCursor,omitempty" label:"下一页游标"`
}

type attachmentCursor struct {
	Scope string `json:"scope"`
	After string `json:"after"`
}

func (s *Service) handleAttachmentCandidates(w http.ResponseWriter, r *http.Request) {
	s.handleFileCandidates(w, r, false)
}

func (s *Service) handleRepositoryCandidates(w http.ResponseWriter, r *http.Request) {
	s.handleFileCandidates(w, r, true)
}

func (s *Service) handleFileCandidates(w http.ResponseWriter, r *http.Request, repository bool) {
	scope, ok := s.componentScope(w, r, "operator")
	if !ok {
		return
	}
	if strings.TrimSpace(scope.app) == "" || strings.TrimSpace(scope.env) == "" || scope.actor.ID == "" {
		httpx.Fail(w, 404, "环境不可用")
		return
	}
	invalid := func(field string) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "文件查询参数无效", map[string]any{"field": field})
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		invalid("q")
		return
	}
	for _, key := range []string{"q", "limit", "cursor"} {
		if len(values[key]) > 1 {
			invalid(key)
			return
		}
	}
	pg, ok := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	if !utf8.ValidString(pg.Query) || strings.ContainsRune(pg.Query, 0) {
		invalid("q")
		return
	}
	source := "deploy-attachments"
	validID := selectableAttachmentID
	if repository {
		source = "deploy-software-files"
		validID = software.ValidDistributionID
	}
	binding := store.TokenDigest(strings.Join([]string{source, scope.env, scope.app, scope.actor.SubjectType, scope.actor.ID, pg.Query}, "\x00"))
	var cursor attachmentCursor
	if token := strings.TrimSpace(values.Get("cursor")); token != "" {
		if len(token) > 32768 || httpx.DecodeCursor(token, &cursor) != nil || cursor.Scope != binding || !validID(cursor.After) || httpx.EncodeCursor(cursor) != token {
			invalid("cursor")
			return
		}
	}
	if repository {
		page, err := scope.repositoryPage(r.Context(), pg.Query, cursor.After, pg.Limit)
		if err != nil {
			repositoryStepError(w, err)
			return
		}
		if len(page.Items) > pg.Limit {
			page.Items = page.Items[:pg.Limit]
			page.NextCursor = httpx.EncodeCursor(attachmentCursor{Scope: binding, After: page.Items[pg.Limit-1].ID})
		}
		httpx.WriteJSON(w, http.StatusOK, page)
		return
	}
	page, err := scope.attachmentPage(r.Context(), pg.Query, cursor.After, pg.Limit)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if len(page.Items) > pg.Limit {
		page.Items = page.Items[:pg.Limit]
		page.NextCursor = httpx.EncodeCursor(attachmentCursor{Scope: binding, After: page.Items[pg.Limit-1].ID})
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

// New choices must be literal IDs. Keep the existing attachment scheme, but
// never offer locations or expressions that resolve to a different ID at run time.
func selectableAttachmentID(id string) bool {
	if id == "" || len(id) > 4096 || strings.TrimSpace(id) != id || !utf8.ValidString(id) || sqlstep.HasParentPathSegment(id) {
		return false
	}
	key, _ := recordformat.CutFile(id)
	return key != "" && !strings.ContainsAny(key, "/\\:\x00\r\n?#") && !strings.Contains(key, "${") &&
		!strings.Contains(key, "[userid]") && !strings.Contains(key, "[appid]")
}

// Scan a bounded batch at a time. Invalid binary or stale rows do not fill a
// page and must not create a dangling cursor. Content stays local to validation.
func (s componentScope) attachmentPage(ctx context.Context, q, after string, limit int) (TemplateAttachmentCandidates, error) {
	page := TemplateAttachmentCandidates{Items: make([]TemplateAttachmentCandidate, 0, limit+1)}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `DECLARE attachment_page NO SCROLL CURSOR FOR
 SELECT id,display_name,lower(digest),body FROM (
   SELECT id,regexp_replace(coalesce(nullif(filename,''),name),'^.*[/\\]','') AS display_name,digest,body
   FROM software_artifacts WHERE project_id=$1 AND app_id=$1 AND artifact_type='template_attachment'
    AND storage_kind='inline' AND body IS NOT NULL AND octet_length(body)<=$2
    AND id COLLATE "C" > $3
 ) a
 WHERE $4='' OR strpos(lower(display_name),lower($4))>0 OR strpos(lower(id),lower($4))>0
 ORDER BY id COLLATE "C"`, s.app, contract.MaxArchive, after, q)
	if err != nil {
		return page, err
	}
	for len(page.Items) <= limit {
		rows, err := tx.QueryContext(ctx, "FETCH FORWARD 8 FROM attachment_page")
		if err != nil {
			return page, err
		}
		n := 0
		for len(page.Items) <= limit && rows.Next() {
			n++
			var it TemplateAttachmentCandidate
			var body sql.RawBytes
			if err := rows.Scan(&it.ID, &it.Name, &it.SHA256, &body); err != nil {
				rows.Close()
				return page, err
			}
			if !selectableAttachmentID(it.ID) || !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
				continue
			}
			sum := sha256.Sum256(body)
			if hex.EncodeToString(sum[:]) != it.SHA256 {
				continue
			}
			it.Name = contract.ArchiveFilename(strings.TrimSpace(it.Name))
			it.SizeBytes = int64(len(body))
			page.Items = append(page.Items, it)
		}
		if err := rows.Close(); err != nil {
			return page, err
		}
		if err := rows.Err(); err != nil {
			return page, err
		}
		if n < 8 {
			break
		}
	}
	return page, nil
}

const repositoryCandidatesPath = "/environments/{project}/deploy/software-files/candidates"

type SoftwareFileCandidates struct {
	Items      []software.DistributionFile `json:"items" label:"可分发的仓库文件" required:"true"`
	NextCursor string                      `json:"nextCursor,omitempty" label:"下一页游标"`
}

func fileCandidateOperation(description string) openapi.OperationOverride {
	return openapi.OperationOverride{
		Description: description,
		QueryParameters: []map[string]any{
			{"name": "q", "in": "query", "description": "按文件名或文件编号搜索，按字面匹配", "schema": map[string]any{"type": "string"}},
			{"name": "limit", "in": "query", "description": "每页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}},
			{"name": "cursor", "in": "query", "description": "同一来源、用户、环境、应用和搜索条件的上一页游标", "schema": map[string]any{"type": "string"}},
		},
	}
}

var errRepositoryAccess = errors.New("没有仓库访问权限")

func repositoryStepError(w http.ResponseWriter, err error) {
	if errors.Is(err, errRepositoryAccess) {
		httpx.Fail(w, http.StatusForbidden, "当前环境的仓库文件访问权限不足")
		return
	}
	httpx.InternalError(w, err)
}

// Check each permission separately. AnyOf would allow a reader to edit a
// template. Admission already has its own execution gate and needs only read.
func (s templateScope) repositoryAccess(ctx context.Context, tx *sql.Tx, actor string, maintain bool) error {
	if strings.TrimSpace(s.env) == "" || strings.TrimSpace(s.app) == "" || actor == "" {
		return errRepositoryAccess
	}
	var bound bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`, s.env).Scan(&bound); err != nil {
		return err
	}
	if !bound {
		return errRepositoryAccess
	}
	grants := []string{perm.PermOpsRecordRead}
	if maintain {
		grants = append(grants, perm.PermDeployTemplateWrite)
	}
	for _, grant := range grants {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: actor, EnvID: s.env, ScopeType: perm.ScopeEnvironment, Permission: grant})
		if err != nil {
			return err
		}
		if !d.Allowed {
			return errRepositoryAccess
		}
	}
	return nil
}

func (s componentScope) repositoryPage(ctx context.Context, q, after string, limit int) (SoftwareFileCandidates, error) {
	var page SoftwareFileCandidates
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	scope := templateScope{s.env, s.app}
	if err = scope.repositoryAccess(ctx, tx, s.actor.ID, true); err != nil {
		return page, err
	}
	page.Items, err = software.ListDistributionFiles(ctx, tx, s.app, q, after, limit+1, contract.MaxArchive)
	return page, err
}

func repositorySource(cfg map[string]any) bool {
	_, id := cfg["repositoryFileId"]
	_, sha := cfg["repositoryFileSha256"]
	return id || sha
}

func validRepositoryPair(e stepErrors) bool {
	cfg := e.st.Config
	id, _ := cfg["repositoryFileId"].(string)
	digest, _ := cfg["repositoryFileSha256"].(string)
	valid := true
	if !software.ValidDistributionID(id) {
		e.config("repositoryFileId", "请选择本环境可分发的仓库文件")
		valid = false
	}
	if !validDigest(digest) || strings.ToLower(digest) != digest {
		e.config("repositoryFileSha256", "请使用所选仓库文件的小写 SHA-256 摘要")
		valid = false
	}
	// Only persist the selector and normal sendFile options. In particular
	// a client-supplied body, location or alternate source is never retained.
	for key := range cfg {
		switch key {
		case "repositoryFileId", "repositoryFileSha256", "targetPath", "execUser", "hosts", "user", "group", "mode", "timeout":
		case "filePath", "sourcePath", "kittingFile", "content":
			e.config("repositoryFileId", "仓库文件不能与其他文件来源混用")
			return false
		default:
			e.config("repositoryFileId", "仓库文件仅接受编号、摘要和标准分发选项")
			return false
		}
	}
	return valid
}

const invalidRepositoryFile = "仓库文件不可用或内容已变化，请重新选择"

// All template write paths, including inherited and disabled steps, converge
// here under the existing model lock. Persist only the identifier and pin.
func (s templateScope) checkRepositoryWrites(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor, base templateSnapshot, req TemplateRecord) bool {
	ctx := r.Context()
	checked := false
	for i, st := range req.Steps {
		if !repositorySource(st.Config) {
			continue
		}
		if !checked {
			if req.ReadOnly || req.SourceVersionID != "" || base.ReadOnly {
				httpx.FailField(w, fmt.Sprintf("steps[%d].config.repositoryFileId", i), "仅普通环境模板可以选择仓库文件")
				return false
			}
			if base.ID != "" && base.storedApp != s.app {
				versionFailure(w, errScope)
				return false
			}
			if err := s.repositoryAccess(ctx, tx, actor.ID, true); err != nil {
				repositoryStepError(w, err)
				return false
			}
			checked = true
		}
		id, _ := st.Config["repositoryFileId"].(string)
		digest, _ := st.Config["repositoryFileSha256"].(string)
		_, err := software.ResolveDistributionText(ctx, tx, s.app, id, digest, contract.MaxArchive)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.FailField(w, fmt.Sprintf("steps[%d].config.repositoryFileId", i), invalidRepositoryFile)
			return false
		}
		if err != nil {
			repositoryStepError(w, err)
			return false
		}
	}
	return true
}

func (c stepContext) repositoryText(in fileInput) ([]byte, error) {
	tx, err := c.db.BeginTx(c.ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	scope := templateScope{c.env, c.app}
	if err = scope.repositoryAccess(c.ctx, tx, c.actor, false); err != nil {
		return nil, err
	}
	return software.ResolveDistributionText(c.ctx, tx, c.app, in.RepositoryFileID, in.RepositoryFileSHA256, contract.MaxArchive)
}
