package legacyappmodel

import (
	"context"
	"database/sql"
	"time"
)

const (
	modelBasementPlugin       = "local-model-basement"
	modelBasementPrefix       = "model-basement-v1:"
	ModelBasementTargetPrefix = "model-base-"
)

// An order is created from an admitted model step. Callers obtain its actor,
// originating action and deadline from the private work record.
type ModelBasementOrder struct {
	Project, App, Actor, Action, ModelJob, ModelTask, Role string
	Deadline                                               time.Time
	Config                                                 ModelBasementConfig
}

// Only registered topology and installation settings can constrain a target.
type ModelBasementConfig struct {
	ArchType, RouterName, AgentLoginAddr, RouterLoginAddr                     string
	LoginParentProtocol, ListenParentProtocol, NginxURL                       string
	RouterChain                                                               []string
	RouterMQPort, RouterHTTPPort, AgentFilePort, MasterPubPort, MasterRepPort int
	MasterEnableEncrypt                                                       *bool
}

type ModelBasementTarget struct {
	ID, Name, Address, NodeID, AssetID, Binding string
	Existing, InitiallyHealthy                  bool
}

type ModelBasementBackend struct {
	Authorize func(context.Context, *sql.Tx, ModelBasementOrder, bool) (bool, error)
	Admit     func(context.Context, *sql.Tx, ModelBasementOrder, ModelBasementTarget) (ModelBasementTarget, error)
	Observe   func(context.Context, *sql.Tx, ModelBasementOrder, ModelBasementTarget) (string, error)
	Report    func(context.Context, *sql.Tx, ModelBasementOrder, []ModelBasementTarget) error
	Expire    func(context.Context, *sql.Tx, ModelBasementOrder, ModelBasementTarget) error
}

func modelBasementBinding(env, app string) string {
	return modelBasementPrefix + resourceNetworkID(env, app)
}

func supportsModelMinion(plugin string) bool {
	return plugin == modelInstallPlugin || supportsBasement(plugin)
}

func supportsBasement(plugin string) bool {
	return plugin == modelBasementPlugin || supportsXAC(plugin)
}

func (s service) canInstallBasement(ctx context.Context, tx *sql.Tx, o ModelBasementOrder, stable bool) (bool, error) {
	b := s.iacInstallMinion.Basement
	if o.Project == "" || o.Project != s.parameterEnvironment || o.App == "" || o.App != s.parameterApp ||
		b.Authorize == nil || b.Admit == nil || b.Observe == nil || b.Expire == nil || o.Role == "agent" && b.Report == nil {
		return false, nil
	}
	return b.Authorize(ctx, tx, o, stable)
}
