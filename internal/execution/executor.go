package execution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// TargetSpec describes a single target produced by StepExecutor.ExpandTargets.
type TargetSpec struct {
	Kind        string // TargetHost, TargetContainer, TargetExternal
	Key         string // Hostname / workload key / external object key
	ServiceName string // Service name used for exec_target_locks
}

// ExpandRequest supplies run/step context when expanding a step into concrete targets.
type ExpandRequest struct {
	EnvID       string
	RunID       string
	StepKey     string
	ServiceName string
	RunInputs   json.RawMessage
	StepInput   json.RawMessage
}

// DispatchRequest supplies immutable execution context to StepExecutor.Dispatch.
// Step executors MUST NOT acquire database/advisory locks directly (lock order is owned
// exclusively by the kernel in lockorder.go).
type DispatchRequest struct {
	EnvID          string
	RunID          string
	StepID         string
	StepKey        string
	TargetID       string
	TargetKind     string
	TargetKey      string
	ServiceName    string
	Actor          string
	AttemptNo      int
	IdempotencyKey string
	RunInputs      json.RawMessage
	StepInput      json.RawMessage
}

// DispatchResult conveys the immediate outcome of StepExecutor.Dispatch.
// If Done is true, Status MUST be a terminal status (succeeded/failed/skipped/cancelled).
// If Done is false, ExternalRef identifies the asynchronous operation for subsequent Query calls.
type DispatchResult struct {
	Done        bool
	Status      string
	ExternalRef string
	Message     string
	Receipt     json.RawMessage
	Output      json.RawMessage
}

// QueryRequest supplies context to StepExecutor.Query for polling an in-flight or unconfirmed target.
type QueryRequest struct {
	EnvID       string
	RunID       string
	StepID      string
	StepKey     string
	TargetID    string
	TargetKind  string
	TargetKey   string
	ServiceName string
	Actor       string
	ExternalRef string
	Receipt     json.RawMessage
	StepInput   json.RawMessage
}

// QueryResult conveys the observed state of an asynchronous target attempt.
type QueryResult struct {
	Done    bool
	Status  string // running, succeeded, failed, cancelled, unconfirmed
	Message string
	Output  json.RawMessage
	Receipt json.RawMessage
}

// CancelRequest supplies context to StepExecutor.Cancel and RevokeCleanup.
type CancelRequest struct {
	EnvID       string
	RunID       string
	StepID      string
	TargetID    string
	TargetKey   string
	Actor       string
	ExternalRef string
	Receipt     json.RawMessage
	Reason      string
}

// StepExecutor is the unified pluggable contract for every step type in Hand Infra OPS
// (方案 6.7 / P5-15 / 问题 32). Adding a new step type requires ONLY registering one
// StepExecutor implementation in the Registry with zero changes to the kernel engine or worker SQL.
type StepExecutor interface {
	Type() string
	Validate(ctx context.Context, input json.RawMessage) error
	ExpandTargets(ctx context.Context, req ExpandRequest) ([]TargetSpec, error)
	Dispatch(ctx context.Context, req DispatchRequest) (DispatchResult, error)
	Query(ctx context.Context, req QueryRequest) (QueryResult, error)
	Cancel(ctx context.Context, req CancelRequest) error
	RevokeCleanup(ctx context.Context, req CancelRequest) error
	TargetsHosts() bool
	IdempotencyKey(req DispatchRequest) string
}

// ExecutorDescriptor exposes step-type capability metadata for step-library UI & OpenAPI (P5-04 / G02 / W05).
type ExecutorDescriptor struct {
	Type              string   `json:"type"`
	DisplayName       string   `json:"displayName"`
	Category          string   `json:"category"`
	TargetsHosts      bool     `json:"targetsHosts"`
	Description       string   `json:"description,omitempty"`
	Available         bool     `json:"available"`
	UnavailableReason string   `json:"unavailableReason,omitempty"`
	FixPath           string   `json:"fixPath,omitempty"`
	Deprecated        bool     `json:"deprecated,omitempty"`
	Requires          []string `json:"requires,omitempty"`
	Implemented       bool     `json:"-"`
	InternalOnly      bool     `json:"-"`
}

// DescribedExecutor is an optional extension interface allowing a StepExecutor to expose
// display name, category, and description for the step library.
type DescribedExecutor interface {
	Descriptor() ExecutorDescriptor
}

// DefaultIdempotencyKey computes a deterministic SHA-256 idempotency key for a target attempt.
func DefaultIdempotencyKey(req DispatchRequest) string {
	raw := fmt.Sprintf("%s|%s|%s|%s|%s|%d", req.EnvID, req.RunID, req.StepKey, req.TargetKind, req.TargetKey, req.AttemptNo)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:16])
}

// Registry stores all registered StepExecutor implementations keyed by step type.
type Registry struct {
	mu        sync.RWMutex
	executors map[string]StepExecutor
}

// NewRegistry returns an empty thread-safe StepExecutor registry.
func NewRegistry() *Registry {
	return &Registry{executors: make(map[string]StepExecutor)}
}

// Register registers a StepExecutor under its Type() key.
func (r *Registry) Register(exec StepExecutor) error {
	if exec == nil {
		return errors.New("step executor is nil")
	}
	typ := strings.TrimSpace(exec.Type())
	if typ == "" {
		return errors.New("step executor type is empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.executors == nil {
		r.executors = make(map[string]StepExecutor)
	}
	r.executors[typ] = exec
	return nil
}

// MustRegister registers a StepExecutor or panics on invalid registration.
func (r *Registry) MustRegister(exec StepExecutor) {
	if err := r.Register(exec); err != nil {
		panic(err)
	}
}

// Get retrieves a registered StepExecutor by exact type name.
func (r *Registry) Get(typ string) (StepExecutor, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	exec, ok := r.executors[strings.TrimSpace(typ)]
	return exec, ok
}

// List returns sorted capability descriptors for every registered StepExecutor.
func (r *Registry) List() []ExecutorDescriptor {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ExecutorDescriptor, 0, len(r.executors))
	for typ, exec := range r.executors {
		if d, ok := exec.(DescribedExecutor); ok {
			desc := d.Descriptor()
			if desc.Type == "" {
				desc.Type = typ
			}
			desc.TargetsHosts = exec.TargetsHosts()
			out = append(out, desc)
			continue
		}
		out = append(out, ExecutorDescriptor{
			Type:         typ,
			DisplayName:  typ,
			Category:     "custom",
			TargetsHosts: exec.TargetsHosts(),
			Available:    true,
			Implemented:  true,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out
}
