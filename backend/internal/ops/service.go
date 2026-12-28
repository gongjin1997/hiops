package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"

	"hiops/internal/httpx"
)

const (
	ModelFileFingerprintPrefix    = "model-send-file-v1/"
	ServiceCheckFingerprintPrefix = "service-check-v1/"
)

func (c BasicClaim) Parameters() json.RawMessage { return c.parameters }

// Service answers the nodes: it hands out jobs and scripts and takes results.
type Service struct {
	DB            *sql.DB
	CredentialKey string
	// OpenEnvDB returns the pool on the tables of one environment.
	OpenEnvDB         func(ctx context.Context, env string) (*sql.DB, error)
	SendStageArtifact func(w http.ResponseWriter, r *http.Request, tx *sql.Tx, a BasicNodeIdentity, c BasicClaim) bool
}

func (s *Service) handleAgentRoute(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAgentRoute(m, method, path, h)
}
