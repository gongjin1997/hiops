package node

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/node/enroll"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
)

const (
	InstalledServicesSchema     = installedServicesSchema
	SaltFileCreateParentsSchema = saltjob.SaltFileCreateParentsSchema
	ValidProvisionTarget        = enroll.ValidProvisionTarget
)

type (
	RegisteredSaltFile        = saltjob.RegisteredSaltFile
	SaltBackupReceipt         = saltjob.SaltBackupReceipt
	SaltFileDispatch          = saltjob.SaltFileDispatch
	SaltFileAdmission         = saltjob.SaltFileAdmission
	SaltScope                 = saltjob.SaltScope
	SaltActionInput           = saltjob.SaltActionInput
	SaltPresenceTarget        = saltjob.SaltPresenceTarget
	SaltFileOutcome           = saltjob.SaltFileOutcome
	InstalledService          = installedService
	InstalledServiceOperation = installedServiceOperation
	InstalledServiceInput     = installedServiceInput
)

func NewSaltFileDispatch(source, destination, requestKey string, makeDirs bool) SaltFileDispatch {
	return saltjob.NewSaltFileDispatch(source, destination, requestKey, makeDirs)
}

func NewSaltPresenceTarget(selector string) SaltPresenceTarget {
	return saltjob.NewSaltPresenceTarget(selector)
}

func NewSaltFileOutcome(state, reason string) SaltFileOutcome {
	return saltjob.NewSaltFileOutcome(state, reason)
}

func ValidSaltSelector(value string) bool { return saltjob.ValidSaltSelector(value) }

func ReserveSaltBackupRow(ctx context.Context, tx *sql.Tx, app, actor string, file RegisteredSaltFile, original, version, digest, foundationTarget string) (SaltBackupReceipt, error) {
	return saltjob.ReserveSaltBackupRow(ctx, tx, app, actor, file, original, version, digest, foundationTarget)
}

func EnqueueSaltFile(ctx context.Context, tx *sql.Tx, app, actor string, in SaltFileDispatch, targets []RegisteredSaltFile) (SaltFileAdmission, error) {
	return saltjob.EnqueueSaltFile(ctx, tx, app, actor, in, targets)
}

func (s *Service) QueueAgentProvisionByHost(r *http.Request, action, version, hostname, address string) (string, bool, error) {
	return s.enrollService().QueueAgentProvisionByHost(r, action, version, hostname, address)
}

func (s *Service) RegisteredSaltFile(ctx context.Context, tx *sql.Tx, control, selector, source, destination string) (RegisteredSaltFile, error) {
	return s.saltJobService().RegisteredSaltFile(ctx, tx, control, selector, source, destination)
}

func (s *Service) RunRegisteredBackup(ctx context.Context, backend *salt.SaltBackend, file RegisteredSaltFile, original, version string, verifyOnly bool, reserve func(context.Context, string) (SaltBackupReceipt, error)) (salt.SaltFileResult, error) {
	return s.saltJobService().RunRegisteredBackup(ctx, backend, file, original, version, verifyOnly, reserve)
}

func (s *Service) ClaimSaltFile(ctx context.Context) (saltjob.SaltFileWork, error) {
	return s.saltJobService().ClaimSaltFile(ctx)
}

func (s *Service) CurrentSaltFileAuthority(ctx context.Context, w saltjob.SaltFileWork) (RegisteredSaltFile, error) {
	return s.saltJobService().CurrentSaltFileAuthority(ctx, w)
}

func (s *Service) RunSaltFileWork(ctx context.Context, w saltjob.SaltFileWork) SaltFileOutcome {
	return s.saltJobService().RunSaltFileWork(ctx, w)
}

func (s *Service) FinishSaltFile(ctx context.Context, w saltjob.SaltFileWork, out SaltFileOutcome) error {
	return s.saltJobService().FinishSaltFile(ctx, w, out)
}

func (s *Service) FinishSaltBackup(ctx context.Context, asset, version, claim, state string) error {
	return s.saltJobService().FinishSaltBackup(ctx, asset, version, claim, state)
}

func (a OriginalAgentAPI) SaltAction(w http.ResponseWriter, r *http.Request) {
	a.saltAction(w, r)
}
