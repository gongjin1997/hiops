package observe

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hiops/internal/httpx"
)

// ServiceCheckSchema defines the observe_checks, observe_check_runs, and observe_check_results tables (方案 5.1).
const ServiceCheckSchema = `
CREATE TABLE IF NOT EXISTS observe_checks(
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 scope_type text NOT NULL CHECK(scope_type IN ('periodic','service','stack')),
 scope_id text NOT NULL DEFAULT '',
 stage text NOT NULL DEFAULT '',
 name text NOT NULL,
 check_type text NOT NULL CHECK(check_type IN ('http','tcp','process','script')),
 executor text NOT NULL CHECK(executor IN ('platform','node')),
 status text NOT NULL DEFAULT 'active' CHECK(status IN ('active','disabled','pending_config')),
 config jsonb NOT NULL DEFAULT '{}'::jsonb,
 startup_delay_seconds int NOT NULL DEFAULT 0 CHECK(startup_delay_seconds >= 0),
 attempts int NOT NULL DEFAULT 1 CHECK(attempts >= 1),
 interval_seconds int NOT NULL DEFAULT 5 CHECK(interval_seconds >= 0),
 timeout_seconds int NOT NULL DEFAULT 10 CHECK(timeout_seconds >= 1),
 pass_threshold_percent int NOT NULL DEFAULT 100 CHECK(pass_threshold_percent BETWEEN 1 AND 100),
 period_seconds int NOT NULL DEFAULT 0 CHECK(period_seconds >= 0),
 alert_after_failures int NOT NULL DEFAULT 3 CHECK(alert_after_failures >= 1),
 consecutive_failures int NOT NULL DEFAULT 0 CHECK(consecutive_failures >= 0),
 last_verdict text NOT NULL DEFAULT '',
 last_run_at timestamptz,
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS observe_checks_project_scope ON observe_checks(project_id,scope_type,scope_id,stage);
CREATE INDEX IF NOT EXISTS observe_checks_periodic_due ON observe_checks(project_id,status,period_seconds) WHERE scope_type='periodic' AND period_seconds>0;

CREATE TABLE IF NOT EXISTS observe_check_runs(
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 check_id text REFERENCES observe_checks(id) ON DELETE SET NULL,
 trigger_type text NOT NULL CHECK(trigger_type IN ('manual','periodic','delivery_start','delivery_test','stack')),
 trigger_ref text NOT NULL DEFAULT '',
 status text NOT NULL CHECK(status IN ('running','passed','failed','timeout','pending_config')),
 total_items int NOT NULL DEFAULT 0,
 passed_items int NOT NULL DEFAULT 0,
 pass_rate int NOT NULL DEFAULT 0,
 summary text NOT NULL DEFAULT '',
 started_by text NOT NULL DEFAULT '',
 started_at timestamptz NOT NULL DEFAULT now(),
 finished_at timestamptz
);
CREATE INDEX IF NOT EXISTS observe_check_runs_project_time ON observe_check_runs(project_id,started_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS observe_check_runs_check_time ON observe_check_runs(check_id,started_at DESC) WHERE check_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS observe_check_runs_trigger ON observe_check_runs(project_id,trigger_type,trigger_ref) WHERE trigger_ref<>'';

CREATE TABLE IF NOT EXISTS observe_check_results(
 id bigserial PRIMARY KEY,
 run_id text NOT NULL REFERENCES observe_check_runs(id) ON DELETE CASCADE,
 check_id text NOT NULL DEFAULT '',
 check_name text NOT NULL DEFAULT '',
 check_type text NOT NULL DEFAULT '',
 executor text NOT NULL DEFAULT '',
 target_host text NOT NULL DEFAULT '',
 attempt int NOT NULL DEFAULT 1,
 verdict text NOT NULL CHECK(verdict IN ('passed','failed','timeout','pending_config')),
 duration_ms bigint NOT NULL DEFAULT 0,
 status_code int NOT NULL DEFAULT 0,
 message text NOT NULL DEFAULT '',
 detail jsonb NOT NULL DEFAULT '{}'::jsonb,
 checked_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS observe_check_results_run ON observe_check_results(run_id,id);
`

const (
	CheckTypeHTTP    = "http"
	CheckTypeTCP     = "tcp"
	CheckTypeProcess = "process"
	CheckTypeScript  = "script"

	ExecutorPlatform = "platform"
	ExecutorNode     = "node"

	CheckStatusActive        = "active"
	CheckStatusDisabled      = "disabled"
	CheckStatusPendingConfig = "pending_config"

	ScopePeriodic = "periodic"
	ScopeService  = "service"
	ScopeStack    = "stack"

	TriggerManual        = "manual"
	TriggerPeriodic      = "periodic"
	TriggerDeliveryStart = "delivery_start"
	TriggerDeliveryTest  = "delivery_test"
	TriggerStack         = "stack"

	VerdictPassed        = "passed"
	VerdictFailed        = "failed"
	VerdictTimeout       = "timeout"
	VerdictPendingConfig = "pending_config"
)

// CheckConfig holds type-specific check parameters serialized as JSONB in observe_checks.config.
type CheckConfig struct {
	// HTTP check fields
	Method             string            `json:"method,omitempty" label:"请求方法" enum:"GET,HEAD,POST" desc:"HTTP 检查默认 GET"`
	URL                string            `json:"url,omitempty" label:"目标地址" desc:"HTTP 或 HTTPS 地址，待配置时可留空"`
	Headers            map[string]string `json:"headers,omitempty" label:"请求头"`
	ExpectStatusMin    int               `json:"expectStatusMin,omitempty" label:"期望状态码下限" minimum:"0" maximum:"599" desc:"上下限均为 0 时使用 200 至 399，否则下限为 100 至 599"`
	ExpectStatusMax    int               `json:"expectStatusMax,omitempty" label:"期望状态码上限" minimum:"0" maximum:"599" desc:"单填下限时沿用下限，非零上限须为 100 至 599 且不低于下限"`
	ExpectBodyContains string            `json:"expectBodyContains,omitempty" label:"响应正文包含的文本"`

	// TCP check fields
	Host string `json:"host,omitempty" label:"目标主机" desc:"TCP 主机名或地址，待配置时可留空"`
	Port int    `json:"port,omitempty" label:"目标端口" minimum:"0" maximum:"65535" desc:"TCP 端口为 1 至 65535，0 表示尚未配置"`

	// Process check fields (node executor only)
	ProcessName    string `json:"processName,omitempty" label:"进程名" desc:"进程名和匹配规则至少填写一项，待配置时除外"`
	ProcessPattern string `json:"processPattern,omitempty" label:"进程匹配规则"`
	MinInstances   int    `json:"minInstances,omitempty" label:"最少进程实例数" minimum:"0" maximum:"1000" desc:"0 按 1 处理"`

	// Node target hosts (optional; node executor checks)
	TargetHosts []string `json:"targetHosts,omitempty" label:"目标主机列表"`

	// Script check fields (node executor only)
	ScriptID       string            `json:"scriptId,omitempty" label:"脚本编号" desc:"脚本编号、名称或摘要可定位脚本，待配置时可留空"`
	ScriptName     string            `json:"scriptName,omitempty" label:"脚本名称"`
	ScriptType     string            `json:"scriptType,omitempty" label:"脚本类型" enum:"shell,sh,python,python3"`
	ScriptDigest   string            `json:"scriptDigest,omitempty" label:"脚本摘要"`
	ExecuteUser    string            `json:"executeUser,omitempty" label:"执行用户"`
	ScriptArgs     map[string]string `json:"scriptArgs,omitempty" label:"脚本参数"`
	ExpectExitCode *int              `json:"expectExitCode,omitempty" label:"期望退出码" desc:"脚本检查默认 0"`
}

// CheckDefinition describes one persisted service check rule in observe_checks.
type CheckDefinition struct {
	ID                   string      `json:"id" label:"检查编号" desc:"创建时可保留原编号，更新以路径编号为准"`
	ProjectID            string      `json:"projectId" label:"环境编号" desc:"以路径环境为准"`
	ScopeType            string      `json:"scopeType" label:"归属类型" enum:"periodic,service,stack" desc:"独立检查默认 periodic，编辑时保留原归属"`
	ScopeID              string      `json:"scopeId,omitempty" label:"归属对象编号"`
	Stage                string      `json:"stage,omitempty" label:"检查阶段" desc:"编辑时保留原阶段"`
	Name                 string      `json:"name" label:"检查名称" required:"true" minLength:"1" maxLength:"128" pattern:"\\S"`
	CheckType            string      `json:"checkType" label:"检查类型" required:"true" enum:"http,tcp,process,script"`
	Executor             string      `json:"executor" label:"执行位置" enum:"platform,node" desc:"HTTP 和 TCP 默认在平台执行，进程和脚本仅在节点执行"`
	Status               string      `json:"status" label:"检查状态" enum:"active,disabled,pending_config" desc:"待配置状态允许缺少检查目标"`
	Config               CheckConfig `json:"config" label:"检查配置" desc:"按检查类型提供相应配置，待配置时可省略"`
	StartupDelaySeconds  int         `json:"startupDelaySeconds" label:"启动等待秒数" minimum:"0" maximum:"3600"`
	Attempts             int         `json:"attempts" label:"执行次数" minimum:"0" maximum:"20" desc:"0 按 1 处理"`
	IntervalSeconds      int         `json:"intervalSeconds" label:"执行间隔秒数" minimum:"0" maximum:"300"`
	TimeoutSeconds       int         `json:"timeoutSeconds" label:"单次超时秒数" minimum:"0" maximum:"120" desc:"0 按 10 处理"`
	PassThresholdPercent int         `json:"passThresholdPercent" label:"通过率阈值百分比" minimum:"0" maximum:"100" desc:"0 按 100 处理"`
	PeriodSeconds        int         `json:"periodSeconds" label:"周期检查间隔秒数" minimum:"0" maximum:"86400" desc:"0 表示不按周期执行"`
	AlertAfterFailures   int         `json:"alertAfterFailures" label:"连续失败告警阈值" minimum:"0" maximum:"100" desc:"0 按 3 处理"`
	ConsecutiveFailures  int         `json:"consecutiveFailures" label:"连续失败次数"`
	LastVerdict          string      `json:"lastVerdict,omitempty" label:"上次检查结果"`
	LastRunAt            *time.Time  `json:"lastRunAt,omitempty" label:"上次检查时间"`
	CreatedBy            string      `json:"createdBy,omitempty" label:"创建人编号"`
	CreatedAt            time.Time   `json:"createdAt" label:"创建时间"`
	UpdatedBy            string      `json:"updatedBy,omitempty" label:"更新人编号"`
	UpdatedAt            time.Time   `json:"updatedAt" label:"更新时间"`
}

// CheckRun records one execution of a single check or a multi-check batch.
type CheckRun struct {
	ID          string        `json:"id"`
	ProjectID   string        `json:"projectId"`
	CheckID     string        `json:"checkId,omitempty"`
	TriggerType string        `json:"triggerType"`
	TriggerRef  string        `json:"triggerRef,omitempty"`
	Status      string        `json:"status"`
	TotalItems  int           `json:"totalItems"`
	PassedItems int           `json:"passedItems"`
	PassRate    int           `json:"passRate"`
	Summary     string        `json:"summary"`
	StartedBy   string        `json:"startedBy,omitempty"`
	StartedAt   time.Time     `json:"startedAt"`
	FinishedAt  *time.Time    `json:"finishedAt,omitempty"`
	Results     []CheckResult `json:"results,omitempty"`
}

// CheckResult records the outcome of one attempt for one check item on one target.
type CheckResult struct {
	ID         int64          `json:"id,omitempty"`
	RunID      string         `json:"runId,omitempty"`
	CheckID    string         `json:"checkId,omitempty"`
	CheckName  string         `json:"checkName"`
	CheckType  string         `json:"checkType"`
	Executor   string         `json:"executor"`
	TargetHost string         `json:"targetHost,omitempty"`
	Attempt    int            `json:"attempt"`
	Verdict    string         `json:"verdict"`
	DurationMS int64          `json:"durationMs"`
	StatusCode int            `json:"statusCode,omitempty"`
	Message    string         `json:"message"`
	Detail     map[string]any `json:"detail,omitempty"`
	CheckedAt  time.Time      `json:"checkedAt"`
}

// CheckValidationError indicates invalid check configuration input.
type CheckValidationError struct {
	Message string
	fields  *httpx.FieldErrors
}

func (e *CheckValidationError) Error() string { return e.Message }

// NormalizeAndValidateCheck applies defaults and validates a CheckDefinition.
// If the check target is incomplete and allowPending is true (or status is explicitly
// pending_config), Status is set to CheckStatusPendingConfig instead of failing.
func NormalizeAndValidateCheck(def *CheckDefinition, allowPending bool) error {
	if def == nil {
		return &CheckValidationError{Message: "检查定义不能为空"}
	}
	fields := normalizeCheckFields(def, allowPending)
	if fields.Any() {
		return &CheckValidationError{Message: fields.List()[0].Message}
	}
	return nil
}

// Shared rules produce all field errors; non-HTTP callers retain the first
// domain message and the same defaults used by definition writes.
func normalizeCheckFields(def *CheckDefinition, allowPending bool) *httpx.FieldErrors {
	var fe httpx.FieldErrors
	def.Name = strings.TrimSpace(def.Name)
	if def.Name == "" || len([]rune(def.Name)) > 128 {
		fe.Add("name", "检查名称不能为空且不能超过 128 个字符")
	}
	def.ScopeType = strings.TrimSpace(def.ScopeType)
	if def.ScopeType == "" {
		def.ScopeType = ScopePeriodic
	}
	switch def.ScopeType {
	case ScopePeriodic, ScopeService, ScopeStack:
	default:
		fe.Add("scopeType", "检查归属范围无效")
	}
	def.ScopeID = strings.TrimSpace(def.ScopeID)
	def.Stage = strings.TrimSpace(def.Stage)

	def.CheckType = strings.ToLower(strings.TrimSpace(def.CheckType))
	switch def.CheckType {
	case CheckTypeHTTP, CheckTypeTCP, CheckTypeProcess, CheckTypeScript:
	default:
		fe.Add("checkType", "检查类型仅支持 http、tcp、process、script")
	}

	def.Executor = strings.ToLower(strings.TrimSpace(def.Executor))
	if def.Executor == "" {
		if def.CheckType == CheckTypeProcess || def.CheckType == CheckTypeScript {
			def.Executor = ExecutorNode
		} else {
			def.Executor = ExecutorPlatform
		}
	}
	switch def.Executor {
	case ExecutorPlatform:
		if def.CheckType == CheckTypeProcess || def.CheckType == CheckTypeScript {
			fe.Add("executor", "进程检查与脚本检查只能在节点侧执行")
		}
	case ExecutorNode:
	default:
		fe.Add("executor", "执行位置仅支持 platform 或 node")
	}

	def.Status = strings.ToLower(strings.TrimSpace(def.Status))
	if def.Status == "" {
		def.Status = CheckStatusActive
	}
	switch def.Status {
	case CheckStatusActive, CheckStatusDisabled, CheckStatusPendingConfig:
	default:
		fe.Add("status", "检查状态仅支持 active、disabled、pending_config")
	}

	if def.StartupDelaySeconds < 0 || def.StartupDelaySeconds > 3600 {
		fe.Add("startupDelaySeconds", "启动等待时间须在 0 至 3600 秒之间")
	}
	if def.Attempts == 0 {
		def.Attempts = 1
	}
	if def.Attempts < 1 || def.Attempts > 20 {
		fe.Add("attempts", "执行次数须在 1 至 20 次之间")
	}
	if def.IntervalSeconds < 0 || def.IntervalSeconds > 300 {
		fe.Add("intervalSeconds", "执行间隔须在 0 至 300 秒之间")
	}
	if def.TimeoutSeconds == 0 {
		def.TimeoutSeconds = 10
	}
	if def.TimeoutSeconds < 1 || def.TimeoutSeconds > 120 {
		fe.Add("timeoutSeconds", "单次超时时间须在 1 至 120 秒之间")
	}
	if def.PassThresholdPercent == 0 {
		def.PassThresholdPercent = 100
	}
	if def.PassThresholdPercent < 1 || def.PassThresholdPercent > 100 {
		fe.Add("passThresholdPercent", "通过率阈值须在 1 至 100 之间")
	}
	if def.PeriodSeconds < 0 || def.PeriodSeconds > 86400 {
		fe.Add("periodSeconds", "周期检查间隔须在 0 至 86400 秒之间")
	}
	if def.AlertAfterFailures == 0 {
		def.AlertAfterFailures = 3
	}
	if def.AlertAfterFailures < 1 || def.AlertAfterFailures > 100 {
		fe.Add("alertAfterFailures", "连续失败告警阈值须在 1 至 100 之间")
	}

	missing := normalizeCheckConfig(def.CheckType, &def.Config, &fe)
	if len(missing) > 0 {
		if allowPending || def.Status == CheckStatusPendingConfig {
			def.Status = CheckStatusPendingConfig
		} else {
			for _, field := range missing {
				fe.Add(field, pendingConfigReason(def.CheckType))
			}
		}
	}
	return &fe
}

func pendingConfigReason(checkType string) string {
	switch checkType {
	case CheckTypeHTTP:
		return "HTTP 检查缺少目标 URL，请补全配置"
	case CheckTypeTCP:
		return "TCP 检查缺少目标主机或端口，请补全配置"
	case CheckTypeProcess:
		return "进程检查缺少进程名或匹配规则，请补全配置"
	case CheckTypeScript:
		return "脚本检查缺少已登记脚本标识，请补全配置"
	default:
		return "检查配置不完整，请补全配置"
	}
}

func normalizeCheckConfig(checkType string, cfg *CheckConfig, fe *httpx.FieldErrors) (missing []string) {
	switch checkType {
	case CheckTypeHTTP:
		cfg.Method = strings.ToUpper(strings.TrimSpace(cfg.Method))
		if cfg.Method == "" {
			cfg.Method = http.MethodGet
		}
		switch cfg.Method {
		case http.MethodGet, http.MethodHead, http.MethodPost:
		default:
			fe.Add("config.method", "HTTP 检查方法仅支持 GET、HEAD、POST")
		}
		minSet, maxSet := cfg.ExpectStatusMin != 0, cfg.ExpectStatusMax != 0
		if !minSet && !maxSet {
			cfg.ExpectStatusMin = 200
			cfg.ExpectStatusMax = 399
		} else if !maxSet {
			cfg.ExpectStatusMax = cfg.ExpectStatusMin
		}
		const rangeMessage = "期望状态码范围须在 100 至 599 之间且下限不大于上限"
		badMin := cfg.ExpectStatusMin < 100 || cfg.ExpectStatusMin > 599
		badMax := cfg.ExpectStatusMax < 100 || cfg.ExpectStatusMax > 599
		reversed := !badMin && !badMax && cfg.ExpectStatusMin > cfg.ExpectStatusMax
		if badMin || reversed {
			fe.Add("config.expectStatusMin", rangeMessage)
		}
		if (maxSet && badMax) || reversed {
			fe.Add("config.expectStatusMax", rangeMessage)
		}
		cfg.URL = strings.TrimSpace(cfg.URL)
		if cfg.URL == "" {
			return []string{"config.url"}
		}
		u, parseErr := url.Parse(cfg.URL)
		if parseErr != nil || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") || strings.TrimSpace(u.Hostname()) == "" {
			fe.Add("config.url", "HTTP 检查 URL 须为合法的 http 或 https 地址")
		}
		return nil
	case CheckTypeTCP:
		cfg.Host = strings.TrimSpace(cfg.Host)
		if cfg.Host == "" {
			// A target without a host is incomplete, including migrated rules.
			missing = append(missing, "config.host")
		} else if strings.ContainsAny(cfg.Host, " \t\r\n/") {
			fe.Add("config.host", "TCP 检查主机地址格式不合法")
		}
		if cfg.Port == 0 {
			missing = append(missing, "config.port")
		} else if cfg.Host != "" && (cfg.Port < 1 || cfg.Port > 65535) {
			fe.Add("config.port", "TCP 端口须在 1 至 65535 之间")
		}
		return missing

	case CheckTypeProcess:
		cfg.ProcessName = strings.TrimSpace(cfg.ProcessName)
		cfg.ProcessPattern = strings.TrimSpace(cfg.ProcessPattern)
		if cfg.MinInstances == 0 {
			cfg.MinInstances = 1
		}
		if cfg.MinInstances < 1 || cfg.MinInstances > 1000 {
			fe.Add("config.minInstances", "最少进程实例数须在 1 至 1000 之间")
		}
		if cfg.ProcessName == "" && cfg.ProcessPattern == "" {
			return []string{"config.processName", "config.processPattern"}
		}
		return nil

	case CheckTypeScript:
		cfg.ScriptID = strings.TrimSpace(cfg.ScriptID)
		cfg.ScriptName = strings.TrimSpace(cfg.ScriptName)
		cfg.ScriptType = strings.ToLower(strings.TrimSpace(cfg.ScriptType))
		cfg.ScriptDigest = strings.ToLower(strings.TrimSpace(cfg.ScriptDigest))
		cfg.ExecuteUser = strings.TrimSpace(cfg.ExecuteUser)
		if cfg.ScriptType != "" {
			switch cfg.ScriptType {
			case "shell", "sh", "python", "python3":
			default:
				fe.Add("config.scriptType", "脚本检查类型仅支持 shell、sh、python、python3")
			}
		}
		if cfg.ExpectExitCode == nil {
			zero := 0
			cfg.ExpectExitCode = &zero
		}
		if cfg.ScriptID == "" && cfg.ScriptName == "" && cfg.ScriptDigest == "" {
			return []string{"config.scriptId", "config.scriptName", "config.scriptDigest"}
		}
		return nil
	}
	return nil
}

// IsPendingConfig reports whether the check definition requires configuration before running.
func IsPendingConfig(def CheckDefinition) bool {
	if def.Status == CheckStatusPendingConfig {
		return true
	}
	var fe httpx.FieldErrors
	missing := normalizeCheckConfig(def.CheckType, &def.Config, &fe)
	return !fe.Any() && len(missing) > 0
}

// CheckEvaluation summarizes a verdict over attempts or a multi-check batch.
type CheckEvaluation struct {
	Verdict     string
	TotalItems  int
	PassedItems int
	PassRate    int
	Summary     string
}

// EvaluateAttempts aggregates repeated attempts of a single check definition
// into one of the four verdicts: passed, failed, timeout, pending_config.
func EvaluateAttempts(results []CheckResult, thresholdPercent int) CheckEvaluation {
	if thresholdPercent < 1 || thresholdPercent > 100 {
		thresholdPercent = 100
	}
	total := len(results)
	if total == 0 {
		return CheckEvaluation{Verdict: VerdictFailed, Summary: "未产生检查结果"}
	}
	var passed, failed, timedOut, pending int
	for _, r := range results {
		switch r.Verdict {
		case VerdictPassed:
			passed++
		case VerdictTimeout:
			timedOut++
		case VerdictPendingConfig:
			pending++
		default:
			failed++
		}
	}
	if pending > 0 && passed == 0 && failed == 0 && timedOut == 0 {
		msg := results[0].Message
		if msg == "" {
			msg = "检查项待配置，请补全检查目标"
		}
		return CheckEvaluation{
			Verdict:     VerdictPendingConfig,
			TotalItems:  total,
			PassedItems: 0,
			PassRate:    0,
			Summary:     msg,
		}
	}
	rate := passed * 100 / total
	if rate >= thresholdPercent {
		return CheckEvaluation{
			Verdict:     VerdictPassed,
			TotalItems:  total,
			PassedItems: passed,
			PassRate:    rate,
			Summary:     fmt.Sprintf("检查通过（%d/%d，通过率 %d%% >= 阈值 %d%%）", passed, total, rate, thresholdPercent),
		}
	}
	if timedOut > 0 && failed == 0 {
		return CheckEvaluation{
			Verdict:     VerdictTimeout,
			TotalItems:  total,
			PassedItems: passed,
			PassRate:    rate,
			Summary:     fmt.Sprintf("检查超时（通过 %d/%d，超时 %d 次，通过率 %d%% < 阈值 %d%%）", passed, total, timedOut, rate, thresholdPercent),
		}
	}
	return CheckEvaluation{
		Verdict:     VerdictFailed,
		TotalItems:  total,
		PassedItems: passed,
		PassRate:    rate,
		Summary:     fmt.Sprintf("检查未通过（通过 %d/%d，失败 %d 次，超时 %d 次，通过率 %d%% < 阈值 %d%%）", passed, total, failed, timedOut, rate, thresholdPercent),
	}
}

// EvaluateRun aggregates per-item verdicts for a multi-check run (e.g. a service's startup/test checks).
// Verdicts follow four states:
//   - pending_config: at least one item is pending_config and no item failed or timed out
//   - passed: executable pass rate >= thresholdPercent and no item is pending_config
//   - timeout: pass rate < thresholdPercent and all non-passed executable items timed out
//   - failed: pass rate < thresholdPercent with at least one failure
func EvaluateRun(itemVerdicts []string, thresholdPercent int) CheckEvaluation {
	if thresholdPercent < 1 || thresholdPercent > 100 {
		thresholdPercent = 100
	}
	total := len(itemVerdicts)
	if total == 0 {
		return CheckEvaluation{
			Verdict:     VerdictPassed,
			TotalItems:  0,
			PassedItems: 0,
			PassRate:    100,
			Summary:     "无启用的检查项",
		}
	}
	var passed, failed, timedOut, pending int
	for _, v := range itemVerdicts {
		switch v {
		case VerdictPassed:
			passed++
		case VerdictTimeout:
			timedOut++
		case VerdictPendingConfig:
			pending++
		default:
			failed++
		}
	}
	if pending > 0 && failed == 0 && timedOut == 0 {
		return CheckEvaluation{
			Verdict:     VerdictPendingConfig,
			TotalItems:  total,
			PassedItems: passed,
			PassRate:    passed * 100 / total,
			Summary:     fmt.Sprintf("存在 %d 项待配置检查，请补全服务检查配置后继续", pending),
		}
	}
	rate := passed * 100 / total
	if pending == 0 && rate >= thresholdPercent {
		return CheckEvaluation{
			Verdict:     VerdictPassed,
			TotalItems:  total,
			PassedItems: passed,
			PassRate:    rate,
			Summary:     fmt.Sprintf("服务检查通过（%d/%d，通过率 %d%%）", passed, total, rate),
		}
	}
	if failed == 0 && timedOut > 0 {
		return CheckEvaluation{
			Verdict:     VerdictTimeout,
			TotalItems:  total,
			PassedItems: passed,
			PassRate:    rate,
			Summary:     fmt.Sprintf("服务检查超时（通过 %d/%d，超时 %d 项）", passed, total, timedOut),
		}
	}
	return CheckEvaluation{
		Verdict:     VerdictFailed,
		TotalItems:  total,
		PassedItems: passed,
		PassRate:    rate,
		Summary:     fmt.Sprintf("服务检查失败（通过 %d/%d，失败 %d 项，超时 %d 项）", passed, total, failed, timedOut),
	}
}

func marshalCheckConfig(cfg CheckConfig) ([]byte, error) {
	return json.Marshal(cfg)
}

func unmarshalCheckConfig(raw []byte) (CheckConfig, error) {
	var cfg CheckConfig
	if len(raw) == 0 {
		return cfg, nil
	}
	err := json.Unmarshal(raw, &cfg)
	return cfg, err
}
