package engineering

import (
	"context"
	"database/sql"

	"hiops/internal/observe"
)

// Service runs service checks on nodes.
type Service struct {
	OpenEnvDB      func(ctx context.Context, env string) (*sql.DB, error)
	ObserveService func() *observe.Service
}
