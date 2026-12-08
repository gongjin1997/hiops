package release

import (
	"context"
	"database/sql"
)

const MaxConfigurationBytes = maxConfigurationBytes

type (
	CatalogConfig     = catalogConfig
	ChangeSpec        = changeSpec
	ChangePlan        = changePlan
	ChangeDecision    = changeDecision
	ChangeBatch       = changeBatch
	ReleaseWork       = releaseWork
	ReleaseTaskReport = releaseTaskReport
	ReleaseAgentView  = releaseAgentView
)

func CatalogToken() (string, string, error) {
	return catalogToken()
}

func CatalogString(value string, maxBytes int) bool {
	return catalogString(value, maxBytes)
}

func CatalogConflict(err error) bool {
	return catalogConflict(err)
}

func InsertCatalogConfig(ctx context.Context, tx *sql.Tx, projectID string, config CatalogConfig) error {
	return insertCatalogConfig(ctx, tx, projectID, config)
}

func RandomReleaseLease() (string, error) {
	return randomReleaseLease()
}

func AddReleaseEvent(ctx context.Context, tx *sql.Tx, release, task, node, kind, status string, progress int, message string) error {
	return addReleaseEvent(ctx, tx, release, task, node, kind, status, progress, message)
}

func RefreshRelease(ctx context.Context, tx *sql.Tx, id string) error {
	return refreshRelease(ctx, tx, id)
}

func ReleaseConflictIfMissing(err error, message string) error {
	return releaseConflictIfMissing(err, message)
}

func RecoverReleaseTasks(ctx context.Context, tx *sql.Tx, project, node string) error {
	return recoverReleaseTasks(ctx, tx, project, node)
}

func UpdateReleaseReport(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, task string, report ReleaseTaskReport) (ReleaseAgentView, error) {
	return updateReleaseReport(ctx, tx, agent, task, report)
}

func (s *Service) TakeReleaseTask(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, softwareInstall bool) (*ReleaseWork, error) {
	return s.takeReleaseTask(ctx, tx, agent, softwareInstall)
}

func (s *Service) SweepReleases(ctx context.Context) error {
	return s.sweepReleases(ctx)
}

func (s *Service) SweepReleaseProject(ctx context.Context, project string) error {
	return s.sweepReleaseProject(ctx, project)
}

func (s *Service) ReserveRelease(ctx context.Context, tx *sql.Tx, project, actor, key, fingerprint string, input ReleaseInput) (string, bool, error) {
	return s.reserveRelease(ctx, tx, project, actor, key, fingerprint, input)
}

func (s *Service) ReadReleaseDetail(ctx context.Context, project, id string) (ReleaseRecord, error) {
	return s.readReleaseDetail(ctx, project, id)
}

func (s *Service) HostSoftwareDirectory(project string, create bool) (string, error) {
	return s.hostSoftwareDirectory(project, create)
}
