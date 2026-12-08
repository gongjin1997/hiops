package observe

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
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
	Method             string            `json:"method,omitempty"`
	URL                string            `json:"url,omitempty"`
	Headers            map[string]string `json:"headers,omitempty"`
	ExpectStatusMin    int               `json:"expectStatusMin,omitempty"`
	ExpectStatusMax    int               `json:"expectStatusMax,omitempty"`
	ExpectBodyContains string            `json:"expectBodyContains,omitempty"`

	// TCP check fields
	Host string `json:"host,omitempty"`
	Port int    `json:"port,omitempty"`

	// Process check fields (node executor only)
	ProcessName    string `json:"processName,omitempty"`
	ProcessPattern string `json:"processPattern,omitempty"`
	MinInstances   int    `json:"minInstances,omitempty"`

	// Node target hosts (optional; node executor checks)
	TargetHosts []string `json:"targetHosts,omitempty"`

	// Script check fields (node executor only)
	ScriptID       string            `json:"scriptId,omitempty"`
	ScriptName     string            `json:"scriptName,omitempty"`
	ScriptType     string            `json:"scriptType,omitempty"`
	ScriptDigest   string            `json:"scriptDigest,omitempty"`
	ExecuteUser    string            `json:"executeUser,omitempty"`
	ScriptArgs     map[string]string `json:"scriptArgs,omitempty"`
	ExpectExitCode *int              `json:"expectExitCode,omitempty"`
}

// CheckDefinition describes one persisted service check rule in observe_checks.
type CheckDefinition struct {
	ID                   string      `json:"id"`
	ProjectID            string      `json:"projectId"`
	ScopeType            string      `json:"scopeType"`
	ScopeID              string      `json:"scopeId,omitempty"`
	Stage                string      `json:"stage,omitempty"`
	Name                 string      `json:"name"`
	CheckType            string      `json:"checkType"`
	Executor             string      `json:"executor"`
	Status               string      `json:"status"`
	Config               CheckConfig `json:"config"`
	StartupDelaySeconds  int         `json:"startupDelaySeconds"`
	Attempts             int         `json:"attempts"`
	IntervalSeconds      int         `json:"intervalSeconds"`
	TimeoutSeconds       int         `json:"timeoutSeconds"`
	PassThresholdPercent int         `json:"passThresholdPercent"`
	PeriodSeconds        int         `json:"periodSeconds"`
	AlertAfterFailures   int         `json:"alertAfterFailures"`
	ConsecutiveFailures  int         `json:"consecutiveFailures"`
	LastVerdict          string      `json:"lastVerdict,omitempty"`
	LastRunAt            *time.Time  `json:"lastRunAt,omitempty"`
	CreatedBy            string      `json:"createdBy,omitempty"`
	CreatedAt            time.Time   `json:"createdAt"`
	UpdatedBy            string      `json:"updatedBy,omitempty"`
	UpdatedAt            time.Time   `json:"updatedAt"`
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
}

func (e *CheckValidationError) Error() string { return e.Message }

// NormalizeAndValidateCheck applies defaults and validates a CheckDefinition.
// If the check target is incomplete and allowPending is true (or status is explicitly
// pending_config), Status is set to CheckStatusPendingConfig instead of failing.
func NormalizeAndValidateCheck(def *CheckDefinition, allowPending bool) error {
	if def == nil {
		return &CheckValidationError{Message: "检查定义不能为空"}
	}
	def.Name = strings.TrimSpace(def.Name)
	if def.Name == "" || len([]rune(def.Name)) > 128 {
		return &CheckValidationError{Message: "检查名称不能为空且不能超过 128 个字符"}
	}
	def.ScopeType = strings.TrimSpace(def.ScopeType)
	if def.ScopeType == "" {
		def.ScopeType = ScopePeriodic
	}
	switch def.ScopeType {
	case ScopePeriodic, ScopeService, ScopeStack:
	default:
		return &CheckValidationError{Message: "检查归属范围无效"}
	}
	def.ScopeID = strings.TrimSpace(def.ScopeID)
	def.Stage = strings.TrimSpace(def.Stage)

	def.CheckType = strings.ToLower(strings.TrimSpace(def.CheckType))
	switch def.CheckType {
	case CheckTypeHTTP, CheckTypeTCP, CheckTypeProcess, CheckTypeScript:
	default:
		return &CheckValidationError{Message: "检查类型仅支持 http、tcp、process、script"}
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
			return &CheckValidationError{Message: "进程检查与脚本检查只能在节点侧执行"}
		}
	case ExecutorNode:
	default:
		return &CheckValidationError{Message: "执行位置仅支持 platform 或 node"}
	}

	def.Status = strings.ToLower(strings.TrimSpace(def.Status))
	if def.Status == "" {
		def.Status = CheckStatusActive
	}
	switch def.Status {
	case CheckStatusActive, CheckStatusDisabled, CheckStatusPendingConfig:
	default:
		return &CheckValidationError{Message: "检查状态仅支持 active、disabled、pending_config"}
	}

	if def.StartupDelaySeconds < 0 || def.StartupDelaySeconds > 3600 {
		return &CheckValidationError{Message: "启动等待时间须在 0 至 3600 秒之间"}
	}
	if def.Attempts == 0 {
		def.Attempts = 1
	}
	if def.Attempts < 1 || def.Attempts > 20 {
		return &CheckValidationError{Message: "执行次数须在 1 至 20 次之间"}
	}
	if def.IntervalSeconds < 0 || def.IntervalSeconds > 300 {
		return &CheckValidationError{Message: "执行间隔须在 0 至 300 秒之间"}
	}
	if def.TimeoutSeconds == 0 {
		def.TimeoutSeconds = 10
	}
	if def.TimeoutSeconds < 1 || def.TimeoutSeconds > 120 {
		return &CheckValidationError{Message: "单次超时时间须在 1 至 120 秒之间"}
	}
	if def.PassThresholdPercent == 0 {
		def.PassThresholdPercent = 100
	}
	if def.PassThresholdPercent < 1 || def.PassThresholdPercent > 100 {
		return &CheckValidationError{Message: "通过率阈值须在 1 至 100 之间"}
	}
	if def.PeriodSeconds < 0 || def.PeriodSeconds > 86400 {
		return &CheckValidationError{Message: "周期检查间隔须在 0 至 86400 秒之间"}
	}
	if def.AlertAfterFailures == 0 {
		def.AlertAfterFailures = 3
	}
	if def.AlertAfterFailures < 1 || def.AlertAfterFailures > 100 {
		return &CheckValidationError{Message: "连续失败告警阈值须在 1 至 100 之间"}
	}

	pending, err := normalizeAndValidateConfig(def.CheckType, &def.Config)
	if err != nil {
		return err
	}
	if pending {
		if allowPending || def.Status == CheckStatusPendingConfig {
			def.Status = CheckStatusPendingConfig
		} else {
			return &CheckValidationError{Message: pendingConfigReason(def.CheckType)}
		}
	} else if def.Status == CheckStatusPendingConfig {
		// Configuration is still marked pending explicitly only if caller requested pending_config with empty target;
		// once target is populated, allow keeping explicit pending_config if set or active otherwise.
	}
	return nil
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
		return "脚本检查缺少已批准脚本标识，请补全配置"
	default:
		return "检查配置不完整，请补全配置"
	}
}

func normalizeAndValidateConfig(checkType string, cfg *CheckConfig) (pending bool, err error) {
	switch checkType {
	case CheckTypeHTTP:
		cfg.Method = strings.ToUpper(strings.TrimSpace(cfg.Method))
		if cfg.Method == "" {
			cfg.Method = http.MethodGet
		}
		switch cfg.Method {
		case http.MethodGet, http.MethodHead, http.MethodPost:
		default:
			return false, &CheckValidationError{Message: "HTTP 检查方法仅支持 GET、HEAD、POST"}
		}
		if cfg.ExpectStatusMin == 0 && cfg.ExpectStatusMax == 0 {
			cfg.ExpectStatusMin = 200
			cfg.ExpectStatusMax = 399
		} else if cfg.ExpectStatusMax == 0 {
			cfg.ExpectStatusMax = cfg.ExpectStatusMin
		}
		if cfg.ExpectStatusMin < 100 || cfg.ExpectStatusMax > 599 || cfg.ExpectStatusMin > cfg.ExpectStatusMax {
			return false, &CheckValidationError{Message: "期望状态码范围须在 100 至 599 之间且下限不大于上限"}
		}
		cfg.URL = strings.TrimSpace(cfg.URL)
		if cfg.URL == "" {
			return true, nil
		}
		u, parseErr := url.Parse(cfg.URL)
		if parseErr != nil || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") || strings.TrimSpace(u.Hostname()) == "" {
			return false, &CheckValidationError{Message: "HTTP 检查 URL 须为合法的 http 或 https 地址"}
		}
		return false, nil

	case CheckTypeTCP:
		cfg.Host = strings.TrimSpace(cfg.Host)
		if cfg.Host == "" && cfg.Port == 0 {
			return true, nil
		}
		if cfg.Host == "" || strings.ContainsAny(cfg.Host, " \t\r\n/:") {
			if cfg.Host == "" {
				return true, nil
			}
			// Allow IPv6 literals if valid, reject whitespace/slashes
			if strings.ContainsAny(cfg.Host, " \t\r\n/") {
				return false, &CheckValidationError{Message: "TCP 检查主机地址格式不合法"}
			}
		}
		if cfg.Port == 0 {
			return true, nil
		}
		if cfg.Port < 1 || cfg.Port > 65535 {
			return false, &CheckValidationError{Message: "TCP 端口须在 1 至 65535 之间"}
		}
		return false, nil

	case CheckTypeProcess:
		cfg.ProcessName = strings.TrimSpace(cfg.ProcessName)
		cfg.ProcessPattern = strings.TrimSpace(cfg.ProcessPattern)
		if cfg.MinInstances == 0 {
			cfg.MinInstances = 1
		}
		if cfg.MinInstances < 1 || cfg.MinInstances > 1000 {
			return false, &CheckValidationError{Message: "最少进程实例数须在 1 至 1000 之间"}
		}
		if cfg.ProcessName == "" && cfg.ProcessPattern == "" {
			return true, nil
		}
		return false, nil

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
				return false, &CheckValidationError{Message: "脚本检查类型仅支持 shell、sh、python、python3"}
			}
		}
		if cfg.ExpectExitCode == nil {
			zero := 0
			cfg.ExpectExitCode = &zero
		}
		if cfg.ScriptID == "" && cfg.ScriptName == "" && cfg.ScriptDigest == "" {
			return true, nil
		}
		return false, nil
	}
	return false, errors.New("不支持的检查类型")
}

// IsPendingConfig reports whether the check definition requires configuration before running.
func IsPendingConfig(def CheckDefinition) bool {
	if def.Status == CheckStatusPendingConfig {
		return true
	}
	pending, err := normalizeAndValidateConfig(def.CheckType, &def.Config)
	return err == nil && pending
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
