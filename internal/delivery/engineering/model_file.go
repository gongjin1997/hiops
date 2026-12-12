package engineering

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/httpx"
)

const engineeringFileApprovalField = "sealedModelFileApproval"

var errEngineeringFileGraphBusy = errors.New("工程模板正等待受理")

func stripEngineeringFileApproval(config httpx.PortalInput) {
	delete(config, "modelFileApproval")
	delete(config, engineeringFileApprovalField)
	if params := mapField(config, "params"); params != nil {
		delete(params, "modelFileApproval")
		delete(params, engineeringFileApprovalField)
	}
}

func (s *Service) sealEngineeringFileApproval(_ context.Context, _ *sql.Tx, _ *http.Request, _, _, _ string, _ httpx.PortalInput) (string, error) {
	return "", nil
}

func (s *Service) openEngineeringFileApproval(_ context.Context, _ *sql.Tx, item engineeringItem) (string, error) {
	stripEngineeringFileApproval(item.config)
	return "", nil
}
