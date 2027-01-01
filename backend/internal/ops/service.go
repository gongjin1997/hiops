package ops

import (
	"context"
	"database/sql"

	"hiops/internal/agentproto"
)

type Service struct {
	DB            *sql.DB
	CredentialKey string
	StageLocation func(context.Context, *sql.Tx, agentproto.StageArtifactWork, int64, string) (string, error)
}
