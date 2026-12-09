package exec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Channel identifies which host execution transport executes a unit of work.
type Channel string

const (
	ChannelAgent Channel = "agent"
	ChannelSalt  Channel = "salt"
)

// WorkKind describes the high-level operation dispatched to host targets.
type WorkKind string

const (
	WorkScript  WorkKind = "script"
	WorkFile    WorkKind = "file"
	WorkCollect WorkKind = "collect"
	WorkCheck   WorkKind = "check"
)

// Target represents a host selected for unified execution dispatch.
// Callers may leave Channel empty and let the dispatcher resolve each host's
// channel automatically (Go Agent vs Salt).
type Target struct {
	HostID          string
	HostName        string
	Address         string
	Environment     string
	Channel         Channel
	NodeID          string
	NodeEnvironment string
	CredentialHash  string
	SaltMaster      string
	SaltMasterID    int64
	SaltMasterRev   int64
	SaltGrant       string
	SaltAssetID     string
	SaltMinion      string
	Metadata        map[string]string
}

// HostKey returns a stable display/lookup identifier for the target.
func (t Target) HostKey() string {
	if t.HostName != "" {
		return t.HostName
	}
	return t.HostID
}

// Work describes a single host-side operation to dispatch across targets.
type Work struct {
	ID            string
	Environment   string
	App           string
	Actor         string
	Kind          WorkKind
	JobName       string
	JobType       string
	Mode          int
	AllowSalt     bool
	ScriptID      string
	ScriptType    string
	ScriptContent string
	ScriptDigest  string
	ScriptPath    string
	Args          []string
	Parameters    map[string]string
	RunAs         string
	Group         string
	FileMode      uint32
	Backup        bool
	SourcePath    string
	DestPath      string
	Digest        string
	Payload       []byte
	TimeoutSec    int
	Metadata      map[string]string
	Extra         any
}

// Receipt records per-target dispatch or execution results.
type Receipt struct {
	HostID   string            `json:"hostId,omitempty"`
	HostName string            `json:"hostName,omitempty"`
	Address  string            `json:"address,omitempty"`
	Channel  Channel           `json:"channel"`
	TargetID string            `json:"targetId,omitempty"`
	JobID    string            `json:"jobId,omitempty"`
	Status   string            `json:"status"`
	ExitCode *int              `json:"exitCode,omitempty"`
	Message  string            `json:"message,omitempty"`
	Outputs  map[string]string `json:"outputs,omitempty"`
}

// Dispatcher routes host execution work to the appropriate channel (Go Agent or Salt)
// and aggregates per-host receipts in input order.
type Dispatcher interface {
	Dispatch(ctx context.Context, targets []Target, work Work) ([]Receipt, error)
}

// TxDispatcher performs transactional dispatch within an existing database transaction.
type TxDispatcher interface {
	DispatchTx(ctx context.Context, tx *sql.Tx, targets []Target, work Work) ([]Receipt, error)
}

// Resolver assigns a concrete Channel and channel-specific identity to targets
// whose Channel is not yet resolved.
type Resolver func(ctx context.Context, targets []Target, work Work) ([]Target, error)

// Backend executes or enqueues a work batch for a single execution channel.
type Backend func(ctx context.Context, targets []Target, work Work) ([]Receipt, error)

// TxResolver assigns concrete Channels within a database transaction.
type TxResolver func(ctx context.Context, tx *sql.Tx, targets []Target, work Work) ([]Target, error)

// TxBackend enqueues a work batch for a single channel within a database transaction.
type TxBackend func(ctx context.Context, tx *sql.Tx, targets []Target, work Work) ([]Receipt, error)

var (
	ErrEmptyTargets       = errors.New("目标主机列表不能为空")
	ErrUnsupportedChannel = errors.New("不支持的主机执行通道")
	ErrUnsupportedWork    = errors.New("不支持的执行作业类型")
	ErrChannelUnavailable = errors.New("目标主机执行通道不可用")
	ErrHostUnregistered   = errors.New("目标主机未唯一登记在当前环境")
	ErrHostRetired        = errors.New("目标主机已退役")
)

// Router implements Dispatcher, routing mixed Go Agent and Salt target batches
// without requiring callers to pick execution channels.
type Router struct {
	Resolve Resolver
	Agent   Backend
	Salt    Backend
}

// Dispatch resolves target channels if needed, splits mixed batches between
// Go Agent and Salt backends, and returns per-host receipts in original order.
func (r Router) Dispatch(ctx context.Context, targets []Target, work Work) ([]Receipt, error) {
	if len(targets) == 0 {
		return nil, ErrEmptyTargets
	}
	if !validWorkKind(work.Kind) {
		return nil, ErrUnsupportedWork
	}
	resolved := targets
	if needsChannelResolution(targets) {
		if r.Resolve == nil {
			return nil, ErrUnsupportedChannel
		}
		var err error
		resolved, err = r.Resolve(ctx, targets, work)
		if err != nil {
			return nil, err
		}
		if len(resolved) != len(targets) {
			return nil, fmt.Errorf("通道解析结果数量与目标主机不一致: got %d want %d", len(resolved), len(targets))
		}
	}
	agentIdx, agentTargets, saltIdx, saltTargets, err := partitionTargets(resolved)
	if err != nil {
		return nil, err
	}
	out := make([]Receipt, len(resolved))
	if len(agentTargets) > 0 {
		if r.Agent == nil {
			return nil, fmt.Errorf("%w: %s", ErrChannelUnavailable, ChannelAgent)
		}
		receipts, err := r.Agent(ctx, agentTargets, work)
		if err != nil {
			return nil, err
		}
		if err := mergeChannelReceipts(out, agentIdx, agentTargets, ChannelAgent, receipts); err != nil {
			return nil, err
		}
	}
	if len(saltTargets) > 0 {
		if r.Salt == nil {
			return nil, fmt.Errorf("%w: %s", ErrChannelUnavailable, ChannelSalt)
		}
		receipts, err := r.Salt(ctx, saltTargets, work)
		if err != nil {
			return nil, err
		}
		if err := mergeChannelReceipts(out, saltIdx, saltTargets, ChannelSalt, receipts); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// TxRouter implements TxDispatcher for transactional enqueueing across mixed
// Go Agent and Salt target batches.
type TxRouter struct {
	Resolve TxResolver
	Agent   TxBackend
	Salt    TxBackend
}

// DispatchTx resolves target channels if needed, splits mixed batches between
// Go Agent and Salt transactional backends, and aggregates per-host receipts.
func (r TxRouter) DispatchTx(ctx context.Context, tx *sql.Tx, targets []Target, work Work) ([]Receipt, error) {
	if len(targets) == 0 {
		return nil, ErrEmptyTargets
	}
	if !validWorkKind(work.Kind) {
		return nil, ErrUnsupportedWork
	}
	resolved := targets
	if needsChannelResolution(targets) {
		if r.Resolve == nil {
			return nil, ErrUnsupportedChannel
		}
		var err error
		resolved, err = r.Resolve(ctx, tx, targets, work)
		if err != nil {
			return nil, err
		}
		if len(resolved) != len(targets) {
			return nil, fmt.Errorf("通道解析结果数量与目标主机不一致: got %d want %d", len(resolved), len(targets))
		}
	}
	agentIdx, agentTargets, saltIdx, saltTargets, err := partitionTargets(resolved)
	if err != nil {
		return nil, err
	}
	out := make([]Receipt, len(resolved))
	if len(agentTargets) > 0 {
		if r.Agent == nil {
			return nil, fmt.Errorf("%w: %s", ErrChannelUnavailable, ChannelAgent)
		}
		receipts, err := r.Agent(ctx, tx, agentTargets, work)
		if err != nil {
			return nil, err
		}
		if err := mergeChannelReceipts(out, agentIdx, agentTargets, ChannelAgent, receipts); err != nil {
			return nil, err
		}
	}
	if len(saltTargets) > 0 {
		if r.Salt == nil {
			return nil, fmt.Errorf("%w: %s", ErrChannelUnavailable, ChannelSalt)
		}
		receipts, err := r.Salt(ctx, tx, saltTargets, work)
		if err != nil {
			return nil, err
		}
		if err := mergeChannelReceipts(out, saltIdx, saltTargets, ChannelSalt, receipts); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func validWorkKind(kind WorkKind) bool {
	switch kind {
	case WorkScript, WorkFile, WorkCollect, WorkCheck:
		return true
	default:
		return false
	}
}

func needsChannelResolution(targets []Target) bool {
	for _, t := range targets {
		if t.Channel == "" {
			return true
		}
	}
	return false
}

func partitionTargets(targets []Target) (agentIdx []int, agentTargets []Target, saltIdx []int, saltTargets []Target, err error) {
	for i, t := range targets {
		switch t.Channel {
		case ChannelAgent:
			agentIdx = append(agentIdx, i)
			agentTargets = append(agentTargets, t)
		case ChannelSalt:
			saltIdx = append(saltIdx, i)
			saltTargets = append(saltTargets, t)
		default:
			return nil, nil, nil, nil, fmt.Errorf("%w: %q", ErrUnsupportedChannel, t.Channel)
		}
	}
	return agentIdx, agentTargets, saltIdx, saltTargets, nil
}

func mergeChannelReceipts(out []Receipt, indices []int, targets []Target, channel Channel, receipts []Receipt) error {
	if len(receipts) != len(indices) {
		return fmt.Errorf("%s 通道回执数量与主机数不一致: got %d want %d", channel, len(receipts), len(indices))
	}
	for i, idx := range indices {
		rec := receipts[i]
		if rec.Channel == "" {
			rec.Channel = channel
		}
		if rec.HostID == "" {
			rec.HostID = targets[i].HostID
		}
		if rec.HostName == "" {
			rec.HostName = targets[i].HostName
		}
		if rec.Address == "" {
			rec.Address = targets[i].Address
		}
		out[idx] = rec
	}
	return nil
}
