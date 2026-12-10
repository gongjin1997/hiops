package node

import (
	"context"
	"database/sql"
	"hiops/internal/node/salt"
	"net/http"
)

const (
	InstalledServicesSchema     = installedServicesSchema
	SaltFileCreateParentsSchema = saltFileCreateParentsSchema
	ValidProvisionTarget        = validProvisionTarget
)

type (
	RegisteredSaltFile        = registeredSaltFile
	SaltBackupReceipt         = saltBackupReceipt
	SaltFileDispatch          = saltFileDispatch
	SaltFileAdmission         = saltFileAdmission
	SaltScope                 = saltScope
	SaltActionInput           = saltActionInput
	SaltPresenceTarget        = saltPresenceTarget
	SaltFileOutcome           = saltFileOutcome
	InstalledService          = installedService
	InstalledServiceOperation = installedServiceOperation
	InstalledServiceInput     = installedServiceInput
)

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

func (r SaltBackupReceipt) Claim() string  { return r.claim }
func (r SaltBackupReceipt) Digest() string { return r.digest }
func (r SaltBackupReceipt) State() string  { return r.state }
func (r SaltBackupReceipt) Live() bool     { return r.live }
func (r SaltBackupReceipt) Created() bool  { return r.created }

func (a SaltFileAdmission) Job() string { return a.job }
func (s SaltScope) Encode() string      { return s.encode() }

func (w SaltFileWork) Job() string      { return w.job }
func (w SaltFileWork) Previous() string { return w.previous }
func (w SaltFileWork) MakeDirs() bool   { return w.makeDirs }
func (w SaltFileWork) Foundation() bool { return w.foundation }

func (o SaltFileOutcome) State() string  { return o.state }
func (o SaltFileOutcome) Reason() string { return o.reason }

func ValidSaltSelector(value string) bool { return validSaltSelector(value) }

func ReserveSaltBackupRow(ctx context.Context, tx *sql.Tx, app, actor string, file RegisteredSaltFile, original, version, digest, foundationTarget string) (SaltBackupReceipt, error) {
	return reserveSaltBackupRow(ctx, tx, app, actor, file, original, version, digest, foundationTarget)
}

func EnqueueSaltFile(ctx context.Context, tx *sql.Tx, app, actor string, in SaltFileDispatch, targets []RegisteredSaltFile) (SaltFileAdmission, error) {
	return enqueueSaltFile(ctx, tx, app, actor, in, targets)
}

func (s *Service) QueueAgentProvisionByHost(r *http.Request, action, version, hostname, address string) (string, bool, error) {
	return s.queueAgentProvisionByHost(r, action, version, hostname, address)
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

func (a OriginalAgentAPI) SubmitSaltFile(r *http.Request, scope SaltScope, in SaltActionInput) (portalInput, error) {
	return a.submitSaltFile(r, scope, in)
}

func (a OriginalAgentAPI) LookupSaltFile(r *http.Request, scope SaltScope, in SaltActionInput) (portalInput, error) {
	return a.lookupSaltFile(r, scope, in)
}

func (a OriginalAgentAPI) ReadSaltFilePresence(r *http.Request, scope SaltScope, targets []SaltPresenceTarget, destination string) ([]RegisteredSaltFile, error) {
	return a.readSaltFilePresence(r, scope, targets, destination)
}

func (a OriginalAgentAPI) SaltProof(r *http.Request, expires int64, encoded string) string {
	return a.saltProof(r, expires, encoded)
}

func (a OriginalAgentAPI) SaltAction(w http.ResponseWriter, r *http.Request) {
	a.saltAction(w, r)
}

func (a OriginalAgentAPI) BackupSaltTarget(r *http.Request, scope SaltScope, file RegisteredSaltFile, original, version string, verifyOnly bool) (salt.SaltFileResult, error) {
	return a.backupSaltTarget(r, scope, file, original, version, verifyOnly)
}

func (a OriginalAgentAPI) ReserveSaltBackup(r *http.Request, scope SaltScope, file RegisteredSaltFile, original, version, digest string) (SaltBackupReceipt, error) {
	return a.reserveSaltBackup(r, scope, file, original, version, digest)
}
