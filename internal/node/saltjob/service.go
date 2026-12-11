package saltjob

import (
	"context"
	"database/sql"
	"net/http"
	"sync"

	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node/salt"
	"hiops/internal/release"
	"hiops/internal/store"
)

const (
	OriginalSaltAPI             = originalSaltAPI
	SaltFileSchema              = saltFileSchema
	SaltFileCreateParentsSchema = saltFileCreateParentsSchema
	sessionCookieName           = httpx.SessionCookieName
)

type (
	releaseError       = httpx.ReleaseError
	portalInput        = httpx.PortalInput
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

func (s *Service) legacyProject() string { return s.LegacyProject() }
func (s *Service) legacyAppID() string   { return s.LegacyAppID() }
func (s *Service) roleEnvironmentSQL(ctx context.Context, tx *sql.Tx, project string, fn func() error) error {
	return s.RoleEnvironmentSQL(ctx, tx, project, fn)
}
func (s *Service) recordLegacyAudit(r *http.Request, action, target string) {
	s.RecordLegacyAudit(r, action, target)
}
func (s *Service) authorizeIACRoute(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error) {
	return s.AuthorizeIACRoute(ctx, tx, actor, route)
}
func (s *Service) checkBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	if s.CheckBasicScriptRules == nil {
		return nil
	}
	return s.CheckBasicScriptRules(ctx, tx, script)
}

// Exported constructors and accessors.
func NewSaltFileDispatch(source, destination, requestKey string, makeDirs bool) SaltFileDispatch {
	return saltFileDispatch{source: source, destination: destination, requestKey: requestKey, makeDirs: makeDirs}
}
func NewSaltPresenceTarget(selector string) SaltPresenceTarget {
	return saltPresenceTarget{selector: selector}
}
func NewSaltFileOutcome(state, reason string) SaltFileOutcome {
	return saltFileOutcome{state: state, reason: reason}
}

func (f RegisteredSaltFile) Digest() string { return f.digest }
func (f RegisteredSaltFile) Rule() string   { return f.rule }
func (r SaltBackupReceipt) Claim() string   { return r.claim }
func (r SaltBackupReceipt) Digest() string  { return r.digest }
func (r SaltBackupReceipt) State() string   { return r.state }
func (r SaltBackupReceipt) Live() bool      { return r.live }
func (r SaltBackupReceipt) Created() bool   { return r.created }
func (a SaltFileAdmission) Job() string     { return a.job }
func (s SaltScope) Encode() string          { return s.encode() }
func (s SaltScope) Local() map[string]bool  { return s.local() }
func (o SaltObservation) External() []salt.SaltTarget {
	return o.external
}
func (w SaltFileWork) Job() string      { return w.job }
func (w SaltFileWork) Previous() string { return w.previous }
func (w SaltFileWork) MakeDirs() bool   { return w.makeDirs }
func (w SaltFileWork) Foundation() bool { return w.foundation }
func (o SaltFileOutcome) State() string { return o.state }
func (o SaltFileOutcome) Reason() string {
	return o.reason
}

func OriginalSaltType(kind string) bool   { return originalSaltType(kind) }
func ValidSaltSelector(value string) bool { return validSaltSelector(value) }
func OriginalSaltTargets(raw []byte) ([]string, error) {
	return originalSaltTargets(raw)
}
func OriginalAgentRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	return originalAgentRequest(w, r, value)
}
func OriginalAgentEnvelope(status int, data any, message string) portalInput {
	return originalAgentEnvelope(status, data, message)
}
func OriginalAgentResult(w http.ResponseWriter, status int, data any, message string) {
	originalAgentResult(w, status, data, message)
}
func OriginalAgentFailure(w http.ResponseWriter, err error) {
	originalAgentFailure(w, err)
}
func LookupOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (AgentTarget, error) {
	return lookupOriginalAgent(r, tx, project, target)
}
func ResolveOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (AgentTarget, error) {
	return resolveOriginalAgent(r, tx, project, target)
}
func ReserveSaltBackupRow(ctx context.Context, tx *sql.Tx, app, actor string, file RegisteredSaltFile, original, version, digest, foundationTarget string) (SaltBackupReceipt, error) {
	return reserveSaltBackupRow(ctx, tx, app, actor, file, original, version, digest, foundationTarget)
}
func EnqueueSaltFile(ctx context.Context, tx *sql.Tx, app, actor string, in SaltFileDispatch, targets []RegisteredSaltFile) (SaltFileAdmission, error) {
	return enqueueSaltFile(ctx, tx, app, actor, in, targets)
}

func (s *Service) RegisteredSalt() *salt.SaltBackend { return s.registeredSalt() }
func (s *Service) WithSaltFileTables(ctx context.Context, tx *sql.Tx, action func(control string) error) error {
	return s.withSaltFileTables(ctx, tx, action)
}
func (s *Service) ProcessSaltFiles(ctx context.Context) (bool, error) {
	return s.processSaltFileJob(ctx)
}
func (s *Service) ProcessOriginalSaltOps(ctx context.Context) (bool, error) {
	return s.processOriginalSaltOp(ctx)
}
func (s *Service) RegisteredSaltFile(ctx context.Context, tx *sql.Tx, control, selector, source, destination string) (RegisteredSaltFile, error) {
	return s.registeredSaltFile(ctx, tx, control, selector, source, destination)
}
func (s *Service) RunRegisteredBackup(ctx context.Context, backend *salt.SaltBackend, file RegisteredSaltFile, original, version string, verifyOnly bool, reserve func(context.Context, string) (SaltBackupReceipt, error)) (salt.SaltFileResult, error) {
	return s.runRegisteredBackup(ctx, backend, file, original, version, verifyOnly, reserve)
}
func (s *Service) ClaimSaltFile(ctx context.Context) (SaltFileWork, error) {
	return s.claimSaltFile(ctx)
}
func (s *Service) CurrentSaltFileAuthority(ctx context.Context, w SaltFileWork) (RegisteredSaltFile, error) {
	return s.currentSaltFileAuthority(ctx, w)
}
func (s *Service) RunSaltFileWork(ctx context.Context, w SaltFileWork) SaltFileOutcome {
	return s.runSaltFileWork(ctx, w)
}
func (s *Service) FinishSaltFile(ctx context.Context, w SaltFileWork, out SaltFileOutcome) error {
	return s.finishSaltFile(ctx, w, out)
}
func (s *Service) FinishSaltBackup(ctx context.Context, asset, version, claim, state string) error {
	return s.finishSaltBackup(ctx, asset, version, claim, state)
}
func (s *Service) NewAPI() API {
	return originalAgentAPI{server: s, salt: s.registeredSalt()}
}

func (a *API) SetKey(key [32]byte)                             { a.key = key }
func (a API) OriginalAgentTx(r *http.Request) (*sql.Tx, error) { return a.originalAgentTx(r) }
func (a API) SaltProof(r *http.Request, expires int64, encoded string) string {
	return a.saltProof(r, expires, encoded)
}
func (a API) SaltTokenTargets(r *http.Request, token string) (SaltScope, bool) {
	return a.saltTokenTargets(r, token)
}
func (a API) ReadSaltObservation(r *http.Request, targets []string, allowed *SaltScope) (SaltObservation, error) {
	return a.readSaltObservation(r, targets, allowed)
}
func (a API) UpstreamSaltScope(r *http.Request, observation SaltObservation, explicit bool) (SaltScope, error) {
	return a.upstreamSaltScope(r, observation, explicit)
}
func (a API) CanUseSaltFileRules(r *http.Request, scope SaltScope) bool {
	return a.canUseSaltFileRules(r, scope)
}
func (a API) CanUseSaltOps(r *http.Request, scope SaltScope) bool {
	return a.canUseSaltOps(r, scope)
}
func (a API) ScopedSaltPing(w http.ResponseWriter, r *http.Request, targets []string, scope SaltScope, client string) {
	a.scopedSaltPing(w, r, targets, scope, client)
}
func (a API) SaltFileAction(w http.ResponseWriter, r *http.Request, scope SaltScope, in SaltActionInput) {
	a.saltFileAction(w, r, scope, in)
}
func (a API) SaltFilePresence(w http.ResponseWriter, r *http.Request, scope SaltScope, in SaltActionInput) {
	a.saltFilePresence(w, r, scope, in)
}
func (a API) SaltFileBackup(w http.ResponseWriter, r *http.Request, scope SaltScope, in SaltActionInput) {
	a.saltFileBackup(w, r, scope, in)
}
func (a API) SaltScriptAction(w http.ResponseWriter, r *http.Request, scope SaltScope, in SaltActionInput) {
	a.saltScriptAction(w, r, scope, in)
}
func (a API) SaltPushAction(w http.ResponseWriter, r *http.Request, scope SaltScope, in SaltActionInput) {
	a.saltPushAction(w, r, scope, in)
}
func (a API) SaltAttrAction(w http.ResponseWriter, r *http.Request, scope SaltScope, in SaltActionInput) {
	a.saltAttrAction(w, r, scope, in)
}
func (a API) SaltCheckAction(w http.ResponseWriter, r *http.Request, scope SaltScope, in SaltActionInput) {
	a.saltCheckAction(w, r, scope, in)
}
func (a API) SaltFileCheckHashAction(w http.ResponseWriter, r *http.Request, scope SaltScope, in SaltActionInput) {
	a.saltFileCheckHashAction(w, r, scope, in)
}
func (a API) SaltRemoteCopyAction(w http.ResponseWriter, r *http.Request, scope SaltScope, in SaltActionInput) {
	a.saltRemoteCopyAction(w, r, scope, in)
}
func (a API) SubmitSaltFile(r *http.Request, scope SaltScope, in SaltActionInput) (portalInput, error) {
	return a.submitSaltFile(r, scope, in)
}
func (a API) LookupSaltFile(r *http.Request, scope SaltScope, in SaltActionInput) (portalInput, error) {
	return a.lookupSaltFile(r, scope, in)
}
func (a API) ReadSaltFilePresence(r *http.Request, scope SaltScope, targets []SaltPresenceTarget, destination string) ([]RegisteredSaltFile, error) {
	return a.readSaltFilePresence(r, scope, targets, destination)
}
func (a API) BackupSaltTarget(r *http.Request, scope SaltScope, file RegisteredSaltFile, original, version string, verifyOnly bool) (salt.SaltFileResult, error) {
	return a.backupSaltTarget(r, scope, file, original, version, verifyOnly)
}
func (a API) ReserveSaltBackup(r *http.Request, scope SaltScope, file RegisteredSaltFile, original, version, digest string) (SaltBackupReceipt, error) {
	return a.reserveSaltBackup(r, scope, file, original, version, digest)
}

// Package-local shims
func writeJSON(w http.ResponseWriter, code int, v any) { httpx.WriteJSON(w, code, v) }
func internalError(w http.ResponseWriter, err error)   { httpx.InternalError(w, err) }
func validReleaseText(v string, limit int) bool        { return release.ValidReleaseText(v, limit) }
func releaseHash(b []byte) string                      { return release.ReleaseHash(b) }
func uid() string                                      { return store.UID() }
func tokenDigest(raw string) string                    { return store.TokenDigest(raw) }
func audit(ctx context.Context, tx *sql.Tx, project, actor, action, target string) error {
	return auditpkg.Record(ctx, tx, project, actor, action, target)
}
func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return approval.RiskProjectSession(r, tx, iam.LockLocalSession, actor, project, minRole)
}
