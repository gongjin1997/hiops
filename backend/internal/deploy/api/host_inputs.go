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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/ops/scriptread"
	"hiops/internal/software"
)

// The same projection runs at save time and at admission. Only the latter
// supplies parameter values and resolves the file body for the existing adapter.
type stepContext struct {
	key, tokenID  string
	env           string
	ctx           context.Context
	db            *sql.DB
	actor         string
	confirm       string
	sealedParams  map[string]bool
	configTargets map[string]bool
	definitions   map[string]contract.TemplateParam
	values        map[string]string
	component     bool
	softwareTx    *sql.Tx
	installDir    string
	run           bool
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
			if !c.component && c.definitions[key].Type != contract.ParamTypeHost {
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

func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Resolve declared, non-sensitive template references once. Plain literals stay
// unchanged; sensitive or nested refs are rejected.
func (c stepContext) resolveScriptParamValue(raw string) (string, bool, string) {
	// Only an entire optional reference can pass an empty value. The receiving
	// script's rule below must allow it, just as for an empty literal.
	if c.run && !c.component {
		if ref := contract.ParamReference.FindStringSubmatch(raw); ref != nil {
			key := ref[1]
			if def, ok := c.definitions[key]; ok && !def.Sensitive && !def.Required && def.Type == contract.ParamTypeString && c.values[key] == "" {
				return "", true, ""
			}
		}
	}
	return contract.ResolveScriptValue(raw, c.run, func(key string) (string, string) {
		if c.component {
			return "", ""
		}
		def, declared := c.definitions[key]
		if !declared {
			return "", "脚本参数引用的模板参数未声明"
		}
		if def.Sensitive {
			return "", "脚本参数不能引用敏感模板参数"
		}
		if def.Type != contract.ParamTypeString && def.Type != contract.ParamTypeBool && def.Type != contract.ParamTypeHost {
			return "", "脚本参数仅支持引用文本、布尔或主机类型的非敏感参数"
		}
		return c.values[key], ""
	})
}

// 环境模板只能引用本环境的登记。语言和名称由登记提供，摘要由保存时固定。
type scriptInput struct {
	ID     string            `json:"scriptId" required:"true"`
	Digest string            `json:"scriptDigest"`
	User   string            `json:"execUser" required:"true"`
	Hosts  any               `json:"hosts" required:"true" field:"hosts"`
	Params map[string]string `json:"params" field:"stringMap"`
}

func (c stepContext) script(e stepErrors) (map[string]any, error) {
	var in scriptInput
	if !e.decode(&in) || !contract.CheckScriptParams(e.st.Config, e.config) {
		return nil, nil
	}
	hosts := c.hosts(e, in.Hosts)
	if !contract.IACFileUserRegex.MatchString(in.User) {
		e.config("execUser", "请选择有效的执行账号")
	}
	if in.ID == "" || strings.TrimSpace(in.ID) != in.ID || strings.ContainsAny(in.ID, "\r\n\x00") {
		e.config("scriptId", "请选择本环境已登记脚本")
		return nil, nil
	}
	digest := strings.ToLower(in.Digest)
	if digest != "" && !validDigest(digest) {
		e.config("scriptDigest", "脚本摘要须为 SHA-256 十六进制值")
		return nil, nil
	}
	params := in.Params
	in.Params = make(map[string]string, len(params))
	concrete := make(map[string]bool, len(params))
	for _, k := range sortedConfigKeys(params) {
		if scriptread.IsPlatformParam(k) {
			e.config("params."+k, "平台内置参数由执行时提供，请移除")
			continue
		}
		val, known, msg := c.resolveScriptParamValue(params[k])
		if msg != "" {
			e.config("params."+k, msg)
			continue
		}
		in.Params[k], concrete[k] = val, known
	}
	var row scriptread.Registration
	var err error
	if c.softwareTx != nil {
		row, err = scriptread.ByID(c.ctx, c.softwareTx, c.env, in.ID)
	} else {
		row, err = scriptread.ForTemplate(c.ctx, c.db, c.env, in.ID)
	}
	if err != nil {
		key := "scriptId"
		if errors.Is(err, scriptread.ErrContentChanged) {
			key = "scriptDigest"
		}
		if rejection, ok := errors.AsType[httpx.Rejection](err); ok {
			e.config(key, rejection.Error())
		} else if errors.Is(err, sql.ErrNoRows) {
			e.config(key, "该脚本未在当前环境登记或已失效，请重新选择")
		} else {
			return nil, err
		}
		return nil, nil
	}
	registered := row.ScriptDigest
	if !validDigest(registered) || (digest != "" && registered != digest) {
		e.config("scriptDigest", "登记版本已变化，请重新选择脚本")
		return nil, nil
	}
	if row.User != "" && row.User != in.User {
		e.config("execUser", "执行账号与脚本登记不一致")
	}
	var allowed map[string]string
	if json.Unmarshal(row.Rules, &allowed) != nil || allowed == nil {
		e.config("params", "登记的参数规则无效")
		return nil, nil
	}
	for _, k := range slices.Sorted(maps.Keys(in.Params)) {
		expr, ok := allowed[k]
		if !ok {
			e.config("params."+k, "脚本没有登记这个参数，请移除")
			continue
		}
		re, err := agentproto.CompileScriptParamRule(k, expr)
		if err != nil {
			e.config("params."+k, "登记的参数规则无效")
		} else if concrete[k] && !re.MatchString(in.Params[k]) {
			e.config("params."+k, "不符合登记的格式")
		}
	}
	if c.softwareTx != nil {
		if pattern, declared := allowed["HIOPS_HOST"]; declared {
			rule, err := agentproto.CompileScriptParamRule("HIOPS_HOST", pattern)
			if err != nil || len(hosts) != 1 || !rule.MatchString(hosts[0]) {
				e.config("hosts", "节点名称不符合脚本声明的 HIOPS_HOST 格式")
			}
		}
	}
	if c.run {
		for _, k := range slices.Sorted(maps.Keys(allowed)) {
			if _, given := params[k]; given || scriptread.IsPlatformParam(k) {
				continue
			}
			re, err := agentproto.CompileScriptParamRule(k, allowed[k])
			if err != nil {
				e.config("params."+k, "登记的参数规则无效")
			} else if !re.MatchString("") {
				e.config("params."+k, "请填写这个参数")
			}
		}
	}
	if !c.run {
		e.st.Config["scriptDigest"] = registered
	}
	input := map[string]any{"hosts": hosts, "scriptId": row.ScriptID, "scriptName": row.Name, "scriptType": row.ScriptType, "scriptDigest": registered, "executeUser": in.User, "params": in.Params, "timeout": e.st.Policy.TimeoutSeconds}
	if c.installDir != "" && e.st.Key == "install" {
		rule, err := agentproto.CompileScriptParamRule("HIOPS_ARTIFACT_DIR", allowed["HIOPS_ARTIFACT_DIR"])
		if err != nil || !rule.MatchString(c.installDir) {
			e.config("params", "介质暂存目录不符合安装脚本对 HIOPS_ARTIFACT_DIR 的声明")
		}
		input["artifactDir"] = c.installDir
	}
	if c.softwareTx != nil && e.st.Key == "check" {
		input["action"] = "check"
	}
	return input, nil
}

func (c stepContext) file(e stepErrors) (*execution.FileInput, error) {
	var in fileInput
	if !e.decode(&in) {
		return nil, nil
	}
	hosts := c.hosts(e, in.Hosts)
	if !agentproto.ValidOperationPath(in.TargetPath) || utf8.RuneCountInString(in.TargetPath) > 512 || strings.TrimSpace(in.TargetPath) != in.TargetPath {
		e.config("targetPath", "请填写规范的绝对文件路径，不能包含上级目录或超过 512 字")
	}
	if in.User != "" && !contract.IACFileUserRegex.MatchString(in.User) {
		e.config("user", "文件属主无效")
	}
	if in.Group != "" && !contract.IACFileUserRegex.MatchString(in.Group) {
		e.config("group", "文件属组无效")
	}
	if _, err := execution.FileMode(in.Mode); err != nil {
		e.config("mode", err.Error())
	}
	if !validRepositoryPair(e) || !c.run {
		return nil, nil
	}
	err := c.checkRepositoryFile(in)
	if errors.Is(err, sql.ErrNoRows) {
		e.config("repositoryFileId", invalidRepositoryFile)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &execution.FileInput{Hosts: hosts, Path: in.TargetPath, RepositoryFileID: in.RepositoryFileID, RepositoryFileSHA256: in.RepositoryFileSHA256,
		User: in.User, Group: in.Group, Mode: in.Mode, Timeout: e.st.Policy.TimeoutSeconds}, nil
}

const repositoryCandidatesPath = "/environments/{environment}/deploy/software-files/candidates"

func (s *Service) handleRepositoryCandidates(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := scope.snapshot(ctx)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = repositoryAccess(ctx, tx, scope.env, scope.actor.ID, true); err != nil {
		repositoryStepError(w, err)
		return
	}
	software.WriteDistributionPage(w, r, tx, scope.actor)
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
func (s envScope) checkRepositoryFiles(w http.ResponseWriter, r *http.Request, tx *sql.Tx, steps []TemplateStep, preview *httpx.FieldErrors) bool {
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
		_, err := software.ResolveDistribution(ctx, tx, s.env, id, digest, preview == nil)
		if errors.Is(err, sql.ErrNoRows) {
			field := fmt.Sprintf("steps[%d].config.repositoryFileId", i)
			if preview != nil {
				preview.Add(field, invalidRepositoryFile)
				continue
			}
			httpx.FailField(w, field, invalidRepositoryFile)
			return false
		}
		if err != nil {
			repositoryStepError(w, err)
			return false
		}
	}
	return true
}

func (c stepContext) checkRepositoryFile(in fileInput) error {
	tx := c.softwareTx
	var err error
	if tx == nil {
		tx, err = c.db.BeginTx(c.ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return err
		}
		defer tx.Rollback()
	}
	if err = repositoryAccess(c.ctx, tx, c.env, c.actor, false); err != nil {
		return err
	}
	_, err = software.ResolveDistribution(c.ctx, tx, c.env, in.RepositoryFileID, in.RepositoryFileSHA256, false)
	return err
}
