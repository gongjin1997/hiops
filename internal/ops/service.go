package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/objectstore"
)

const (
	ModelFileFingerprintPrefix       = "model-send-file-v1/"
	StackConfigFileFingerprintPrefix = "stack-config-file-v1/"
	ServiceCheckFingerprintPrefix    = "service-check-v1/"

	serviceCheckFingerprintPrefix = ServiceCheckFingerprintPrefix
)

func BasicNodeOperationsSchema() string { return basicNodeOperationsSchema }

// BasicTargetCancelSchema adds cancel_requested_at to ops_basic_targets so running
// agent jobs receive cooperative cancel signals via 5s heartbeat without losing their
// in-flight running state until the node reports back (B20).
const BasicTargetCancelSchema = `
ALTER TABLE ops_basic_targets ADD COLUMN IF NOT EXISTS cancel_requested_at timestamptz;
`

type (
	BasicNodeIdentity    = basicNodeIdentity
	BasicClaim           = basicClaim
	BasicJobInput        = basicJobInput
	BasicServer          = basicServer
	BasicParameters      = basicParameters
	BasicScriptParameter = basicScriptParameter
)

func (c BasicClaim) Parameters() json.RawMessage { return c.parameters }

type Service struct {
	DB            *sql.DB
	RootDB        *sql.DB
	Node          *node.Service
	Storage       objectstore.ObjectStore
	CredentialKey string

	LegacyProject func() string
	LegacyAppID   func() string

	OpenScopedEnv     func(ctx context.Context, env string) (*sql.DB, string, error)
	SendStageArtifact func(w http.ResponseWriter, r *http.Request, tx *sql.Tx, a BasicNodeIdentity, c BasicClaim) bool
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) handleAgentRoute(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAgentRoute(m, method, path, h)
}
