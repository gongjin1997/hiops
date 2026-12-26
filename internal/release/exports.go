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

func CatalogTokenForTest() (string, string, error) {
	return catalogToken()
}

func CatalogConflict(err error) bool {
	return catalogConflict(err)
}

func RandomReleaseLease() (string, error) {
	return randomReleaseLease()
}

func ReleaseConflictIfMissing(err error, message string) error {
	return releaseConflictIfMissing(err, message)
}

func RecoverReleaseTasks(ctx context.Context, tx *sql.Tx, project, node string) error {
	return recoverReleaseTasks(ctx, tx, project, node)
}

func (s *Service) UpdateReleaseReportForTest(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, task string, report ReleaseTaskReport) (ReleaseAgentView, error) {
	return updateReleaseReport(ctx, tx, agent, task, report, s.RecordInventoryChangeTx)
}

func (s *Service) TakeReleaseTaskForTest(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, softwareInstall bool) (*ReleaseWork, error) {
	return s.takeReleaseTask(ctx, tx, agent, softwareInstall)
}

func (s *Service) SweepReleaseProject(ctx context.Context, project string) error {
	return s.sweepReleaseProject(ctx, project)
}

func (s *Service) ReadReleaseDetail(ctx context.Context, project, id string) (ReleaseRecord, error) {
	return s.readReleaseDetail(ctx, project, id)
}

func (s *Service) HostSoftwareDirectoryForTest(project string, create bool) (string, error) {
	return s.hostSoftwareDirectory(project, create)
}
