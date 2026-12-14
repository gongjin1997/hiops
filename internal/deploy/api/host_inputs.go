package api

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/sqlstep"
)

// The same projection runs at save time and at admission. Only the latter
// supplies parameter values and resolves the file body for the existing adapter.
type stepContext struct {
	ctx         context.Context
	db          *sql.DB
	app         string
	actor       string
	confirm     string
	apiParams   map[string]bool
	definitions []TemplateParam
	values      map[string]string
	component   bool
	inspect     bool
	run         bool
}

func (c stepContext) hosts(e stepErrors, raw any) []string {
	text, provided, ok := contract.FormatHostParamValue(raw)
	if !provided || !ok {
		e.config("hosts", "请选择目标主机参数或主机列表")
		return nil
	}
	if strings.Contains(text, "${") {
		tokens := runconfig.ELBHostToken.FindAllStringSubmatch(text, -1)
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

func hostOptions(e stepErrors, account string) int {
	if !contract.IACFileUserRegex.MatchString(account) {
		e.config("execUser", "请选择有效的执行账号")
	}
	seconds := e.st.Policy.TimeoutSeconds
	if raw, ok := e.st.Config["timeout"]; ok {
		n, valid := runconfig.CloudELBInteger(raw, 604800)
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

func (c stepContext) script(e stepErrors) (map[string]any, error) {
	var in scriptInput
	if !e.decode(&in) {
		return nil, nil
	}
	hosts := c.hosts(e, in.Hosts)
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
	if raw, ok := e.st.Config["params"].(map[string]any); ok {
		for _, v := range raw {
			if _, ok := v.(string); !ok {
				e.config("params", "脚本参数值须为文本")
				break
			}
		}
	}
	if raw, ok := e.st.Config["scriptParams"]; ok {
		rows, ok := raw.([]any)
		if !ok || in.Params != nil {
			e.config("scriptParams", "请使用一种脚本参数格式")
		} else {
			in.Params = map[string]string{}
			for i, x := range rows {
				row, _ := x.(map[string]any)
				k, _ := row["key"].(string)
				v, valid := row["value"].(string)
				if _, dup := in.Params[k]; dup || k == "" {
					e.config(fmt.Sprintf("scriptParams[%d].key", i), "脚本参数名不能为空或重复")
				}
				if !valid {
					e.config(fmt.Sprintf("scriptParams[%d].value", i), "脚本参数值须为文本")
				}
				in.Params[k] = v
			}
		}
	}
	if len(in.Params) > 64 {
		e.config("params", "脚本参数不能超过 64 个")
	}
	for key, val := range in.Params {
		if !agentproto.ValidScriptParamName(key) || len(val) > 2048 || strings.ContainsAny(val, "\r\n\x00") {
			e.config("params", "脚本参数名或值无效，请检查名称、换行和 2048 字节上限")
		}
	}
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
			e.config("params", "登记的参数规则无效")
			return nil, nil
		}
		for key := range in.Params {
			if _, ok := allowed[key]; !ok {
				e.config("params", "参数未在脚本中登记，请核对参数名")
				break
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
	return map[string]any{"hosts": hosts, "path": in.TargetPath, "content": content, "execUser": in.ExecUser, "user": in.User, "group": in.Group, "mode": in.Mode, "timeout": timeout}, nil
}

func validKitPath(p string) bool {
	return strings.TrimSpace(p) == p && !strings.ContainsAny(p, "\\:\r\n\x00?#") && utf8.RuneCountInString(p) <= 512 && agentproto.ValidOperationPath("/"+p)
}
