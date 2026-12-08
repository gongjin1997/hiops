package exec

import (
	"context"
	"errors"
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
	WorkScript WorkKind = "script"
	WorkFile   WorkKind = "file"
	WorkCheck  WorkKind = "check"
)

// Target represents a host selected for unified execution dispatch.
type Target struct {
	HostID      string
	Environment string
	Channel     Channel
	NodeID      string
	SaltMaster  string
	SaltMinion  string
}

// Work describes a single host-side operation to dispatch across targets.
type Work struct {
	ID          string
	Environment string
	Kind        WorkKind
	ScriptID    string
	ScriptPath  string
	Args        []string
	RunAs       string
	SourcePath  string
	DestPath    string
	TimeoutSec  int
	Metadata    map[string]string
}

// Receipt records per-target dispatch or execution results.
type Receipt struct {
	HostID   string
	Channel  Channel
	JobID    string
	Status   string
	ExitCode *int
	Message  string
	Outputs  map[string]string
}

// Dispatcher routes host execution work to the appropriate channel (Go Agent or Salt).
type Dispatcher interface {
	Dispatch(ctx context.Context, targets []Target, work Work) ([]Receipt, error)
}

var ErrUnsupportedChannel = errors.New("不支持的主机执行通道")
