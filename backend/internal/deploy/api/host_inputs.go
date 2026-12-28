package api

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	definitions     []contract.TemplateParam
	groupDefs       []contract.TemplateParam
	values          map[string]string
	component       bool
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
			if !c.component && !slices.ContainsFunc(c.definitions, func(p contract.TemplateParam) bool { return p.Key == key && p.Type == contract.ParamTypeHost }) {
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

func execUser(e stepErrors, account string) {
	if !contract.IACFileUserRegex.MatchString(account) {
		e.config("execUser", "请选择有效的执行账号")
	}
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

// Resolve declared, non-sensitive template references once. Plain literals stay
// unchanged; sensitive or nested refs are rejected.
func (c stepContext) resolveScriptParamValue(raw string) (string, bool, string) {
	if !strings.Contains(raw, "${") {
		if len(raw) > 2048 || strings.ContainsAny(raw, "\r\n\x00") {
			return "", true, "参数值不能换行，最多 2048 字节"
		}
		return raw, true, ""
	}
	if strings.ContainsAny(raw, "\r\n\x00") {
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
			if p.Key == refKey && p.Sensitive {
				badMsg = "脚本参数不能引用敏感模板参数"
				return ""
			}
		}
		var def *contract.TemplateParam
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
		if def.Sensitive {
			badMsg = "脚本参数不能引用敏感模板参数"
			return ""
		}
		if def.Type != contract.ParamTypeString && def.Type != contract.ParamTypeBool && def.Type != contract.ParamTypeHost {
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
		if strings.Contains(val, "${") {
			badMsg = "脚本参数值不能包含嵌套变量或表达式"
			return ""
		}
		if strings.ContainsAny(val, "\r\n\x00") {
			badMsg = "参数值不能换行，最多 2048 字节"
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
		return "", false, "参数值不能换行，最多 2048 字节"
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
 WHERE s.version_id=$1 AND v.status='ready'
   AND lower(s.sha256)=$2)`, c.sourceVersionID, digest).Scan(&inVersion); err != nil {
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
	execUser(e, in.User)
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
	raw := e.st.Config["params"]
	params, _ := raw.(map[string]any)
	if raw != nil && params == nil {
		e.config("params", "脚本参数须为键值对象")
	}
	if len(params) > 64 {
		e.config("params", "脚本参数不能超过 64 个")
	}
	in.Params = map[string]string{}
	concrete := map[string]bool{}
	for _, k := range sortedConfigKeys(params) {
		text, isText := params[k].(string)
		if !isText {
			e.config("params."+k, "脚本参数值须为文本")
			continue
		}
		if !agentproto.ValidScriptParamName(k) {
			e.config("params."+k, "参数名只能用字母、数字和下划线，不能以数字开头")
			continue
		}
		val, known, msg := c.resolveScriptParamValue(text)
		if msg != "" {
			e.config("params."+k, msg)
			continue
		}
		in.Params[k], concrete[k] = val, known
	}
	// A selector pins the registered digest. Re-read at admission, without
	// exposing script source in a lookup response or trusting a client digest.
	if in.ID != "" || (c.run && digest != "") {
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
			e.config("params", "登记的参数规则无效")
			return nil, nil
		}
		for _, k := range slices.Sorted(maps.Keys(in.Params)) {
			expr, ok := allowed[k]
			if !ok {
				e.config("params."+k, "脚本没有登记这个参数，请移除")
				continue
			}
			re := paramRule(expr)
			if re == nil {
				e.config("params."+k, "登记的参数规则无效")
			} else if concrete[k] && !re.MatchString(in.Params[k]) {
				e.config("params."+k, "不符合登记的格式")
			}
		}
		if c.run {
			for _, k := range slices.Sorted(maps.Keys(allowed)) {
				if _, given := params[k]; given || isPlatformScriptEnvKey(k) {
					continue
				}
				re := paramRule(allowed[k])
				if re == nil {
					e.config("params."+k, "登记的参数规则无效")
				} else if !re.MatchString("") {
					e.config("params."+k, "请填写这个参数")
				}
			}
		}
		digest, typ, in.Name = registered, kind, name
		if !c.run && in.ID != "" {
			e.st.Config["scriptDigest"] = registered
		}
	}
	return map[string]any{"hosts": hosts, "scriptName": in.Name, "scriptType": typ, "scriptDigest": digest, "executeUser": in.User, "params": in.Params, "timeout": e.st.Policy.TimeoutSeconds}, nil
}

// paramRule compiles the registered pattern of one script parameter.
func paramRule(expr string) *regexp.Regexp {
	if expr == "" || len(expr) > 256 {
		return nil
	}
	re, err := regexp.Compile("^(?:" + expr + ")$")
	if err != nil {
		return nil
	}
	return re
}

func (c stepContext) file(e stepErrors) (map[string]any, error) {
	var in fileInput
	if !e.decode(&in) {
		return nil, nil
	}
	hosts := c.hosts(e, in.Hosts)
	execUser(e, in.ExecUser)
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
	if !validRepositoryPair(e) || !c.run {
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
	return map[string]any{"hosts": hosts, "path": in.TargetPath, "content": string(text), "execUser": in.ExecUser,
		"user": in.User, "group": in.Group, "mode": in.Mode, "timeout": e.st.Policy.TimeoutSeconds}, nil
}

func validKitPath(p string) bool {
	return strings.TrimSpace(p) == p && !strings.ContainsAny(p, "\\:\r\n\x00?#") && utf8.RuneCountInString(p) <= 512 && agentproto.ValidOperationPath("/"+p)
}

type repositoryCursor struct {
	Scope string `json:"scope"`
	After string `json:"after"`
}

func (s *Service) handleRepositoryCandidates(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, "operator")
	if !ok {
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
	binding := store.TokenDigest(strings.Join([]string{"deploy-software-files", scope.env, scope.app, scope.actor.SubjectType, scope.actor.ID, pg.Query}, "\x00"))
	var cursor repositoryCursor
	if token := strings.TrimSpace(values.Get("cursor")); token != "" {
		if len(token) > 32768 || httpx.DecodeCursor(token, &cursor) != nil || cursor.Scope != binding || !software.ValidDistributionID(cursor.After) || httpx.EncodeCursor(cursor) != token {
			invalid("cursor")
			return
		}
	}
	page, err := scope.repositoryPage(r.Context(), pg.Query, cursor.After, pg.Limit)
	if err != nil {
		repositoryStepError(w, err)
		return
	}
	if len(page.Items) > pg.Limit {
		page.Items = page.Items[:pg.Limit]
		page.NextCursor = httpx.EncodeCursor(repositoryCursor{Scope: binding, After: page.Items[pg.Limit-1].ID})
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

const repositoryCandidatesPath = "/environments/{environment}/deploy/software-files/candidates"

type SoftwareFileCandidates struct {
	Items      []software.DistributionFile `json:"items" label:"可分发的仓库文件" required:"true"`
	NextCursor string                      `json:"nextCursor,omitempty" label:"下一页游标"`
}

func fileCandidateOperation(description string) openapi.OperationOverride {
	return openapi.OperationOverride{
		Description: description,
		QueryParameters: []map[string]any{
			{"name": "q", "in": "query", "description": "按文件名、软件名称或编号搜索，按字面匹配", "schema": map[string]any{"type": "string"}},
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
func repositoryAccess(ctx context.Context, tx *sql.Tx, env, actor string, maintain bool) error {
	var bound bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`, env).Scan(&bound); err != nil {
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
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: actor, EnvID: env, ScopeType: perm.ScopeEnvironment, Permission: grant})
		if err != nil {
			return err
		}
		if !d.Allowed {
			return errRepositoryAccess
		}
	}
	return nil
}

func (s envScope) repositoryPage(ctx context.Context, q, after string, limit int) (SoftwareFileCandidates, error) {
	var page SoftwareFileCandidates
	tx, err := s.snapshot(ctx)
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	if err = repositoryAccess(ctx, tx, s.env, s.actor.ID, true); err != nil {
		return page, err
	}
	page.Items, err = software.ListDistributionFiles(ctx, tx, s.env, q, after, limit+1, contract.MaxArchive)
	return page, err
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
	return valid
}

const invalidRepositoryFile = "仓库文件不可用或内容已变化，请重新选择"

// checkRepositoryFiles reads every chosen file again before a template or a
// component is saved. Only the identifier and the pinned digest are stored.
func (s envScope) checkRepositoryFiles(w http.ResponseWriter, r *http.Request, tx *sql.Tx, steps []TemplateStep) bool {
	ctx := r.Context()
	checked := false
	for i, st := range steps {
		if st.Type != "sendFile" {
			continue
		}
		if !checked {
			if err := repositoryAccess(ctx, tx, s.env, s.actor.ID, true); err != nil {
				repositoryStepError(w, err)
				return false
			}
			checked = true
		}
		id, _ := st.Config["repositoryFileId"].(string)
		digest, _ := st.Config["repositoryFileSha256"].(string)
		_, err := software.ResolveDistributionText(ctx, tx, s.env, id, digest, contract.MaxArchive)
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
	if err = repositoryAccess(c.ctx, tx, c.env, c.actor, false); err != nil {
		return nil, err
	}
	return software.ResolveDistributionText(c.ctx, tx, c.env, in.RepositoryFileID, in.RepositoryFileSHA256, contract.MaxArchive)
}
