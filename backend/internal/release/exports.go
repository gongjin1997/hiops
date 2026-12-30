package release

import (
	"context"
	"database/sql"

	"hiops/internal/agentproto"
)

func CatalogTokenForTest() (string, string, error) {
	return catalogToken()
}

func (s *Service) UpdateReleaseReportForTest(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, task string, report agentproto.ReleaseTaskReport) (agentproto.ReleaseReportReply, error) {
	return updateReleaseReport(ctx, tx, agent, task, report, s.RecordInventoryChangeTx)
}

func (s *Service) TakeReleaseTaskForTest(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, softwareInstall bool) (*agentproto.ReleaseWork, error) {
	return s.takeReleaseTask(ctx, tx, agent, softwareInstall)
}

func (s *Service) HostSoftwareDirectoryForTest(project string, create bool) (string, error) {
	return s.hostSoftwareDirectory(project, create)
}
