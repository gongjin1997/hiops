package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
)

const ServiceCheckFingerprintPrefix = "service-check-v1/"

func (c BasicClaim) Parameters() json.RawMessage { return c.parameters }

type Service struct {
	DB            *sql.DB
	CredentialKey string

	OpenEnvDB         func(ctx context.Context, env string) (*sql.DB, error)
	SendStageArtifact func(w http.ResponseWriter, r *http.Request, tx *sql.Tx, a BasicNodeIdentity, c BasicClaim) bool
}
