package engineering

import (
	"database/sql"

	"hiops/internal/observe"
)

// Service runs service checks on nodes.
type Service struct {
	DB             *sql.DB
	LegacyAppID    func() string
	ObserveService func() *observe.Service
}
