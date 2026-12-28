package jobsapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/wire"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

const commandPath = "/environments/{environment}/ops/commands"

func init() {
	schemas := jobSchemas(OpsCommandRequest{})
	openapi.RegisterFragment(openapi.Fragment{Name: "ops_command", Schemas: schemas, Operations: map[string]openapi.OperationOverride{
		"POST " + commandPath: {RequestSchema: "OpsCommandRequest", SuccessStatus: "202", ResponseSchema: "ExecutionRun", QueryParameters: jobKeyHeader(),
			Description: "按当前登记执行脚本，未声明用户参数时可以省略 params。参数须为普通非敏感文本，不得提交凭据或覆盖平台变量。单值最多 2048 字节。"},
	}})
}

type OpsCommandRequest struct {
	Name               string            `json:"name,omitempty" label:"作业名称"`
	Hosts              []string          `json:"hosts" label:"目标主机" required:"true"`
	ScriptID           string            `json:"scriptId" label:"脚本登记编号" required:"true"`
	ScriptName         string            `json:"scriptName" label:"脚本名称" required:"true"`
	ScriptDigest       string            `json:"scriptDigest" label:"登记摘要" required:"true"`
	ScriptType         string            `json:"scriptType" label:"脚本语言" required:"true"`
	ExecuteUser        string            `json:"executeUser,omitempty" label:"执行账号"`
	Timeout            int               `json:"timeout,omitempty" label:"超时秒数" minimum:"0"`
	Params             map[string]string `json:"params,omitempty" label:"声明的普通文本参数" writeOnly:"true"`
	Policy             OpsStepPolicy     `json:"policy,omitempty" label:"执行策略"`
	ConfirmEnvironment string            `json:"confirmEnvironment,omitempty" label:"生产环境确认名称"`
}

func (s *Service) commandRoute(reg func(httpx.RouteSpec, http.HandlerFunc)) {
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: commandPath, Permission: perm.PermOpsCommandExecute,
		Scope: httpx.ScopeEnvironment, Tag: "ops", AsyncAccepted: true, OperationID: "executeOpsCommand",
		Summary: "按已登记脚本和参数声明执行命令", Request: OpsCommandRequest{}},
		s.sourceJob(perm.PermOpsCommandExecute, s.admitCommand))
}

var credentialParam = regexp.MustCompile(`(?i)password|passwd|passphrase|secret|privatekey|accesskey|apikey|authorization|credential|token|kubeconfig|^pwd$`)
var credentialText = regexp.MustCompile(`(?i)-----BEGIN [A-Z ]*PRIVATE KEY-----|^\s*Bearer\s+\S+|://[^\s/:]+:[^\s/@]+@`)

// checkScriptParams returns the parameters to send. A declared parameter left
// out is sent empty when its declared rule accepts an empty value (A-11), so a
// script's optional parameters no longer have to be typed in every time.
func checkScriptParams(w http.ResponseWriter, raw []byte, given map[string]string) (map[string]string, bool) {
	var rules map[string]string
	params := make(map[string]string, len(given))
	maps.Copy(params, given)
	if json.Unmarshal(raw, &rules) != nil || rules == nil || len(rules) > 64 || len(params) > 64 {
		httpx.FailField(w, "params", "请核对脚本声明和参数数量")
		return nil, false
	}
	// Never reflect an undeclared, client-controlled name in an error.
	for k := range params {
		if _, ok := rules[k]; !ok || slices.Contains(version.PlatformScriptEnvKeys, k) {
			httpx.FailField(w, "params", "仅可填写脚本声明的用户参数")
			return nil, false
		}
	}
	var fe httpx.FieldErrors
	for _, k := range slices.Sorted(maps.Keys(rules)) {
		expr := rules[k]
		if !version.ValidScriptParamKey(k) || len(expr) == 0 || len(expr) > 256 {
			httpx.FailField(w, "params", "脚本参数声明不可用")
			return nil, false
		}
		rule, err := regexp.Compile("^(?:" + expr + ")$")
		if err != nil {
			httpx.FailField(w, "params", "脚本参数声明不可用")
			return nil, false
		}
		// Values for these declarations are supplied by the adapter per target.
		if slices.Contains(version.PlatformScriptEnvKeys, k) {
			continue
		}
		value, ok := params[k]
		if !ok && rule.MatchString("") {
			params[k], value, ok = "", "", true
		}
		switch {
		case !ok:
			fe.Add("params."+k, "请提供该声明的参数")
		case len(value) > 2048 || strings.ContainsRune(value, 0):
			fe.Add("params."+k, "参数不能包含空字符或超过 2048 字节")
		case credentialParam.MatchString(strings.ReplaceAll(k, "_", "")) || credentialText.MatchString(value) ||
			wire.ParameterValueSensitive(value, "") || httpx.RedactSensitiveText(value) != value:
			fe.Add("params."+k, "仅可填写普通非敏感文本")
		case !rule.MatchString(value):
			fe.Add("params."+k, "参数不符合登记规则")
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return nil, false
	}
	return params, true
}

func (s *Service) admitCommand(w http.ResponseWriter, r *http.Request, tx *sql.Tx, src jobSource) {
	var req OpsCommandRequest
	if !decodeOpsJobRequest(w, r, &req) {
		return
	}
	var fe httpx.FieldErrors
	checkJobFields(&fe, req.Name, req.Hosts, req.ExecuteUser, req.Policy)
	for _, f := range []struct{ key, value string }{{"scriptId", req.ScriptID}, {"scriptDigest", req.ScriptDigest}, {"scriptName", req.ScriptName}, {"scriptType", req.ScriptType}} {
		if strings.TrimSpace(f.value) == "" || strings.ContainsRune(f.value, 0) {
			fe.Add(f.key, "请选择有效的登记脚本")
		}
	}
	if req.Timeout < 0 {
		fe.Add("timeout", "超时秒数不能为负")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	ctx := r.Context()
	// Match the registry's application lock before selecting a digest.
	// A concurrent new registration may supersede even an unchanged row.
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))", "basic-script:"+src.env); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !src.authorizeWrite(w, r, tx, req.ConfirmEnvironment) || !src.bound(w, ctx, tx) {
		return
	}
	digest := strings.ToLower(req.ScriptDigest)
	script, err := ResolveCommandRegistration(ctx, tx, src.env, digest, req.ScriptID, req.ScriptName, req.ScriptType, req.ExecuteUser)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.InternalError(w, err)
		return
	}
	if err != nil || (script.Kind != "shell" && script.Kind != "python") ||
		strings.TrimSpace(script.Content) == "" || agentproto.ScriptContentDigest(script.Content) != digest {
		httpx.Fail(w, 409, "脚本登记或摘要已变化，请重新选择")
		return
	}
	if strings.TrimSpace(script.User) != script.User {
		httpx.Fail(w, 409, "脚本绑定账号不可用，请重新选择")
		return
	}
	if script.User == "" && !src.checkAccount(w, ctx, tx, req.ExecuteUser) {
		return
	}
	params, ok := checkScriptParams(w, script.Rules, req.Params)
	if !ok {
		return
	}
	title := strings.TrimSpace(req.Name)
	if title == "" {
		title = "命令执行:" + script.Name
	}
	input, err := json.Marshal(map[string]any{
		"hosts": req.Hosts, "scriptId": script.ID, "scriptName": script.Name, "scriptDigest": digest, "scriptType": script.Kind,
		"executeUser": req.ExecuteUser, "timeout": req.Timeout, "params": params,
	})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	s.acceptJob(w, ctx, tx, src, execution.StepSpec{Key: execution.StepOpsCommand, Name: title, ExecutorType: "script",
		Input: input, Policy: req.Policy.toExecutionPolicy()}, "ops.command.execute", len(req.Hosts))
}
