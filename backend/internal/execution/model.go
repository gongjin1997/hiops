// Package execution runs deployment templates, product delivery and operations
// jobs. Each run shares step dependencies, target locks and execution events.
// Workflow orchestration and software releases keep their own state machines.
package execution

import (
	"encoding/json"
	"fmt"
	"math"
	"time"
)

// Canonical 9 execution statuses (方案 6.7 / P5-15).
const (
	StatusPending               = "pending"
	StatusRunning               = "running"
	StatusSucceeded             = "succeeded"
	StatusSucceededWithWarnings = "succeeded_with_warnings"
	StatusFailed                = "failed"
	StatusUnconfirmed           = "unconfirmed"
	StatusManualIntervention    = "manual_intervention"
	StatusSkipped               = "skipped"
	StatusCancelled             = "cancelled"
)

// 执行内核的业务入口。发布和编排分别使用自己的运行记录。
const (
	KindTemplate       = "template"
	KindDeliveryPlan   = "delivery_plan"
	KindDeliveryVerify = "delivery_verify"
	KindOpsJob         = "ops_job"
)

// Target kinds supported by the execution kernel.
const (
	TargetHost      = "host"
	TargetContainer = "container"
	TargetDatabase  = "database"
	TargetExternal  = "external"
)

// Failure actions on step failure.
const (
	OnFailureFail     = "fail"
	OnFailureContinue = "continue"
)

// IsTerminalStatus reports whether st is a terminal run/step/target status.
func IsTerminalStatus(st string) bool {
	switch st {
	case StatusSucceeded, StatusSucceededWithWarnings, StatusFailed, StatusSkipped, StatusCancelled:
		return true
	default:
		return false
	}
}

// IsSuccessLikeStatus reports whether downstream DAG steps may proceed.
func IsSuccessLikeStatus(st string) bool {
	switch st {
	case StatusSucceeded, StatusSucceededWithWarnings, StatusSkipped:
		return true
	default:
		return false
	}
}

// ValidStatus reports whether st is one of the 9 canonical statuses.
func ValidStatus(st string) bool {
	switch st {
	case StatusPending, StatusRunning, StatusSucceeded, StatusSucceededWithWarnings,
		StatusFailed, StatusUnconfirmed, StatusManualIntervention, StatusSkipped, StatusCancelled:
		return true
	default:
		return false
	}
}

// StepPolicy configures retry, failure continuation, host batching, concurrency,
// tolerance, and per-step timeouts (问题 31). Zero values preserve existing strict
// fail-fast defaults.
type StepPolicy struct {
	RetryCount              int    `json:"retryCount,omitempty" label:"失败重试次数" minimum:"0" maximum:"2147483646"`
	RetryIntervalSeconds    int    `json:"retryIntervalSeconds,omitempty" label:"重试间隔（秒）" minimum:"0" maximum:"9223372036"`
	StartAfterSeconds       int    `json:"startAfterSeconds,omitempty" label:"延迟派发时间（秒）" minimum:"0" maximum:"9223372036"`          // B17: delay dispatch after step becomes runnable
	OnFailure               string `json:"onFailure,omitempty" label:"失败处理策略" desc:"默认 fail，continue 表示失败后继续" enum:"fail,continue"` // "fail" (default) or "continue"
	TimeoutSeconds          int    `json:"timeoutSeconds,omitempty" label:"单步超时时间（秒）" minimum:"0" maximum:"9223372036"`
	BatchSize               int    `json:"batchSize,omitempty" label:"分批主机数量" minimum:"0"`
	MaxConcurrency          int    `json:"maxConcurrency,omitempty" label:"最大并发主机数" minimum:"0"`
	FailureTolerancePercent int    `json:"failureTolerancePercent,omitempty" label:"失败容忍比例（%）" minimum:"0" maximum:"100"` // 0..100; default 0
	CancelOthersOnFailure   *bool  `json:"cancelOthersOnFailure,omitempty" label:"超容忍后取消其余目标" desc:"留空默认 true"`           // nil -> default true
}

// 时长会换算为纳秒；目标的总尝试次数和内部错误计数写入 PostgreSQL integer。
const maxPolicySeconds = math.MaxInt64 / int64(time.Second)

func checkLimit(add func(string, string), key string, value int, upper int64) {
	if value < 0 {
		add("policy."+key, "执行策略中的数量和时长不能为负")
	} else if int64(value) > upper {
		add("policy."+key, fmt.Sprintf("执行策略中的值不能超过 %d", upper))
	}
}

func (p StepPolicy) CheckFields(add func(string, string)) {
	checkLimit(add, "retryCount", p.RetryCount, math.MaxInt32-1)
	checkLimit(add, "retryIntervalSeconds", p.RetryIntervalSeconds, maxPolicySeconds)
	checkLimit(add, "startAfterSeconds", p.StartAfterSeconds, maxPolicySeconds)
	checkLimit(add, "timeoutSeconds", p.TimeoutSeconds, maxPolicySeconds)
	checkLimit(add, "batchSize", p.BatchSize, math.MaxInt)
	checkLimit(add, "maxConcurrency", p.MaxConcurrency, math.MaxInt)
	if p.FailureTolerancePercent < 0 || p.FailureTolerancePercent > 100 {
		add("policy.failureTolerancePercent", "步骤的容错比例须在 0..100 之间")
	}
	if p.OnFailure != "" && p.OnFailure != OnFailureFail && p.OnFailure != OnFailureContinue {
		add("policy.onFailure", "请选择停止或继续")
	}
}

// EffectiveOnFailure returns the normalized step failure action.
func (p StepPolicy) EffectiveOnFailure() string {
	if p.OnFailure == OnFailureContinue {
		return OnFailureContinue
	}
	return OnFailureFail
}

// Compare the exact fraction. Rounding one failure in three down to 33%
// would admit the next batch at a 33% limit.
func (p StepPolicy) exceedsFailureTolerance(failed, total int) bool {
	return failed > 0 && int64(failed)*100 > int64(total)*int64(p.FailureTolerancePercent)
}

// EffectiveCancelOthers reports whether sibling targets should be cancelled when
// failure tolerance is exceeded (default true, preserving legacy fail-all semantics).
func (p StepPolicy) EffectiveCancelOthers() bool {
	if p.CancelOthersOnFailure == nil {
		return true
	}
	return *p.CancelOthersOnFailure
}

// EffectiveRetryInterval returns the retry delay duration (default 1s if RetryCount > 0).
func (p StepPolicy) EffectiveRetryInterval() time.Duration {
	if p.RetryIntervalSeconds <= 0 {
		return time.Second
	}
	return time.Duration(p.RetryIntervalSeconds) * time.Second
}

// RunPolicy configures run-level execution limits and error isolation thresholds.
type RunPolicy struct {
	OverallTimeoutSeconds int `json:"overallTimeoutSeconds,omitempty" label:"运行超时秒数" minimum:"0" maximum:"9223372036" desc:"0 表示不设置总期限"` // 0 = no overall deadline
	MaxErrorCount         int `json:"maxErrorCount,omitempty" label:"内部错误次数上限" minimum:"0" maximum:"2147483647" desc:"默认 5 次后转人工处理"`     // default 5 before manual_intervention
}

func (p RunPolicy) CheckFields(add func(string, string)) {
	checkLimit(add, "overallTimeoutSeconds", p.OverallTimeoutSeconds, maxPolicySeconds)
	checkLimit(add, "maxErrorCount", p.MaxErrorCount, math.MaxInt32)
}

// EffectiveMaxErrors returns the consecutive internal error threshold before isolating to manual_intervention.
func (p RunPolicy) EffectiveMaxErrors() int {
	if p.MaxErrorCount <= 0 {
		return 5
	}
	return p.MaxErrorCount
}

// StepSpec defines one DAG step when creating a run.
type StepSpec struct {
	// Only server-side template admission can mark an input as prepared.
	PreparedHostAction bool            `json:"-"`
	PreparedAPI        bool            `json:"-"`
	PreparedConfig     bool            `json:"-"`
	Key                string          `json:"stepKey"`
	Name               string          `json:"name"`
	ExecutorType       string          `json:"executorType"`
	DependsOn          []string        `json:"dependsOn,omitempty"`
	Input              json.RawMessage `json:"input,omitempty"`
	Policy             StepPolicy      `json:"policy,omitempty"`
}

// CreateRunRequest describes a new execution run submitted to the kernel.
type CreateRunRequest struct {
	DatabaseRevisions json.RawMessage `json:"-"`
	EnvID             string          `json:"envId,omitempty"`
	Kind              string          `json:"kind"`
	Name              string          `json:"name"`
	ServiceName       string          `json:"serviceName,omitempty"`
	SourceRef         string          `json:"sourceRef,omitempty"`
	ParentRunID       string          `json:"parentRunId,omitempty"`
	Actor             string          `json:"actor,omitempty"`
	ActorType         string          `json:"actorType,omitempty"`
	IdempotencyKey    string          `json:"idempotencyKey,omitempty"`
	Policy            RunPolicy       `json:"policy,omitempty"`
	Inputs            json.RawMessage `json:"inputs,omitempty"`
	Steps             []StepSpec      `json:"steps"`
}

// RunOwner 在执行记录详情中标明负责操作的原任务。无法核对原任务时保留类型，禁止按执行编号直接操作。
type RunOwner struct {
	Kind string `json:"kind" enum:"stack,project" label:"任务类型"`
	ID   string `json:"id,omitempty" label:"任务编号"`
}

// Run represents a top-level execution in exec_runs.
type Run struct {
	DatabaseRevisions json.RawMessage `json:"-"`
	Owner             *RunOwner       `json:"owner,omitempty" label:"原任务"`
	ID                string          `json:"id"`
	EnvID             string          `json:"envId"`
	Kind              string          `json:"kind"`
	Name              string          `json:"name"`
	ServiceName       string          `json:"serviceName,omitempty"`
	SourceRef         string          `json:"sourceRef,omitempty"`
	ParentRunID       string          `json:"parentRunId,omitempty"`
	Actor             string          `json:"actor"`
	ActorName         string          `json:"actorName,omitempty" label:"执行人姓名"`
	ActorType         string          `json:"actorType"`
	Status            string          `json:"status" enum:"pending,running,succeeded,succeeded_with_warnings,failed,unconfirmed,manual_intervention,skipped,cancelled"`
	Policy            RunPolicy       `json:"policy"`
	Inputs            json.RawMessage `json:"inputs,omitempty"`
	Summary           json.RawMessage `json:"summary,omitempty"`
	ErrorMessage      string          `json:"errorMessage,omitempty"`
	ErrorCount        int             `json:"errorCount"`
	ManualReason      string          `json:"manualReason,omitempty"`
	IdempotencyKey    string          `json:"idempotencyKey,omitempty"`
	Deadline          *time.Time      `json:"deadline,omitempty"`
	CreatedAt         time.Time       `json:"createdAt"`
	StartedAt         *time.Time      `json:"startedAt,omitempty"`
	FinishedAt        *time.Time      `json:"finishedAt,omitempty"`
	UpdatedAt         time.Time       `json:"updatedAt"`
	Steps             []Step          `json:"steps,omitempty"`
}

// Step represents a DAG node inside exec_steps.
type Step struct {
	ID           string          `json:"id"`
	RunID        string          `json:"runId"`
	StepKey      string          `json:"stepKey"`
	Name         string          `json:"name"`
	ExecutorType string          `json:"executorType"`
	Position     int             `json:"position"`
	DependsOn    []string        `json:"dependsOn,omitempty"`
	Input        json.RawMessage `json:"input,omitempty"`
	Policy       StepPolicy      `json:"policy"`
	Status       string          `json:"status"`
	Summary      json.RawMessage `json:"summary,omitempty"`
	ErrorMessage string          `json:"errorMessage,omitempty"`
	StartedAt    *time.Time      `json:"startedAt,omitempty"`
	FinishedAt   *time.Time      `json:"finishedAt,omitempty"`
	UpdatedAt    time.Time       `json:"updatedAt"`
	Targets      []Target        `json:"targets,omitempty"`
}

// Target represents one concrete target object (host, container workload, database or external object) in exec_targets.
type Target struct {
	ID           string          `json:"id"`
	RunID        string          `json:"runId"`
	StepID       string          `json:"stepId"`
	TargetKind   string          `json:"targetKind"`
	TargetKey    string          `json:"targetKey"`
	ServiceName  string          `json:"serviceName,omitempty"`
	BatchIndex   int             `json:"batchIndex"`
	Ordinal      int             `json:"ordinal"`
	Status       string          `json:"status"`
	AttemptCount int             `json:"attemptCount"`
	MaxAttempts  int             `json:"maxAttempts"`
	ExternalRef  string          `json:"externalRef,omitempty"`
	Receipt      json.RawMessage `json:"receipt,omitempty"`
	Output       json.RawMessage `json:"output,omitempty"`
	ErrorMessage string          `json:"errorMessage,omitempty"`
	// ErrorReason 是从 ErrorMessage 里挑出的一句原因，读取时算出来，不入库。
	ErrorReason string     `json:"errorReason,omitempty"`
	NextRetryAt *time.Time `json:"nextRetryAt,omitempty"`
	Deadline    *time.Time `json:"deadline,omitempty"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
	FinishedAt  *time.Time `json:"finishedAt,omitempty"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	Attempts    []Attempt  `json:"attempts,omitempty"`
}

// Attempt represents one immutable execution attempt in exec_attempts.
type Attempt struct {
	ID             string          `json:"id"`
	RunID          string          `json:"runId"`
	StepID         string          `json:"stepId"`
	TargetID       string          `json:"targetId"`
	AttemptNo      int             `json:"attemptNo"`
	IdempotencyKey string          `json:"idempotencyKey"`
	Status         string          `json:"status"`
	ExternalRef    string          `json:"externalRef,omitempty"`
	Message        string          `json:"message,omitempty"`
	Output         json.RawMessage `json:"output,omitempty"`
	StartedAt      time.Time       `json:"startedAt"`
	FinishedAt     *time.Time      `json:"finishedAt,omitempty"`
}

// Event represents an append-only progress event in exec_events for SSE streaming.
type Event struct {
	Seq       int64           `json:"seq"`
	RunID     string          `json:"runId"`
	EnvID     string          `json:"envId"`
	StepID    string          `json:"stepId,omitempty"`
	TargetID  string          `json:"targetId,omitempty"`
	EventType string          `json:"eventType"`
	Status    string          `json:"status"`
	Message   string          `json:"message,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}

// TargetLockKey uniquely identifies a locked service instance in an environment.
type TargetLockKey struct {
	ServiceName string
	TargetKey   string
}

// AdvanceConfig tunes per-execution scheduler batching and burst behavior (问题 29).
type AdvanceConfig struct {
	BatchSize    int           // Max runs claimed per round (default 32)
	MaxBurst     int           // Max consecutive rounds when backlog exists (default 8)
	PollInterval time.Duration // Polling cadence when idle (default 500ms)
	Concurrency  int           // Parallel goroutines advancing claimed runs (default 8)
}

// Normalized returns AdvanceConfig with safe positive defaults.
func (c AdvanceConfig) Normalized() AdvanceConfig {
	if c.BatchSize <= 0 {
		c.BatchSize = 32
	}
	if c.MaxBurst <= 0 {
		c.MaxBurst = 8
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 500 * time.Millisecond
	}
	if c.Concurrency <= 0 {
		c.Concurrency = 8
	}
	return c
}
