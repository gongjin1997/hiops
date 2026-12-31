package ops

import (
	"database/sql"
	"encoding/json"
	"net/http"
)

func (c BasicClaim) Parameters() json.RawMessage { return c.parameters }

type Service struct {
	DB            *sql.DB
	CredentialKey string

	SendStageArtifact func(w http.ResponseWriter, r *http.Request, tx *sql.Tx, a BasicNodeIdentity, c BasicClaim) bool
}
