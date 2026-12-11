package saltjob

import (
	"context"
	"database/sql"
	"net/http"
	"sync"

	"hiops/internal/approval"
	"hiops/internal/iam"
	"hiops/internal/node/salt"
)

const (
	OriginalSaltAPI             = originalSaltAPI
	SaltFileSchema              = saltFileSchema
	SaltFileCreateParentsSchema = saltFileCreateParentsSchema
)

type (
	AgentTarget        = agentTarget
	SaltActionInput    = saltActionInput
	SaltScope          = saltScope
	SaltObservation    = saltObservation
	SaltFileWork       = saltFileWork
	SaltOpWork         = saltOpWork
	RegisteredSaltFile = registeredSaltFile
	SaltBackupReceipt  = saltBackupReceipt
	SaltFileDispatch   = saltFileDispatch
	SaltFileAdmission  = saltFileAdmission
	SaltPresenceTarget = saltPresenceTarget
	SaltFileOutcome    = saltFileOutcome
	API                = originalAgentAPI
)

type SaltState struct {
	Once    sync.Once
	Backend *salt.SaltBackend
}

type Service struct {
	DB                      *sql.DB
	RootDB                  *sql.DB
	SaltState               *SaltState
	CredentialKey           string
	FoundationSendFileRoute string
	LegacyProject           func() string
	LegacyAppID             func() string
	RoleEnvironmentSQL      func(ctx context.Context, tx *sql.Tx, project string, fn func() error) error
	RecordLegacyAudit       func(r *http.Request, action, target string)
	AuthorizeIACRoute       func(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error)
	CheckBasicScriptRules   func(ctx context.Context, tx *sql.Tx, script string) error
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) checkBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	if s.CheckBasicScriptRules == nil {
		return nil
	}
	return s.CheckBasicScriptRules(ctx, tx, script)
}

func NewSaltFileDispatch(source, destination, requestKey string, makeDirs bool) SaltFileDispatch {
	return saltFileDispatch{source: source, destination: destination, requestKey: requestKey, makeDirs: makeDirs}
}
func NewSaltPresenceTarget(selector string) SaltPresenceTarget {
	return saltPresenceTarget{selector: selector}
}
func NewSaltFileOutcome(state, reason string) SaltFileOutcome {
	return saltFileOutcome{state: state, reason: reason}
}

func (f RegisteredSaltFile) Digest() string           { return f.digest }
func (f RegisteredSaltFile) Rule() string             { return f.rule }
func (r SaltBackupReceipt) Claim() string             { return r.claim }
func (r SaltBackupReceipt) Digest() string            { return r.digest }
func (r SaltBackupReceipt) State() string             { return r.state }
func (r SaltBackupReceipt) Live() bool                { return r.live }
func (r SaltBackupReceipt) Created() bool             { return r.created }
func (a SaltFileAdmission) Job() string               { return a.job }
func (o SaltObservation) External() []salt.SaltTarget { return o.external }
func (w SaltFileWork) Job() string                    { return w.job }
func (w SaltFileWork) Previous() string               { return w.previous }
func (w SaltFileWork) MakeDirs() bool                 { return w.makeDirs }
func (w SaltFileWork) Foundation() bool               { return w.foundation }
func (o SaltFileOutcome) State() string               { return o.state }
func (o SaltFileOutcome) Reason() string              { return o.reason }

func (s *Service) NewAPI() API {
	return originalAgentAPI{server: s, salt: s.RegisteredSalt()}
}

func (a *API) SetKey(key [32]byte) { a.key = key }

func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return approval.RiskProjectSession(r, tx, iam.LockLocalSession, actor, project, minRole)
}
