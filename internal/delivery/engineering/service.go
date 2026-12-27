package engineering

import (
	"database/sql"

	"hiops/internal/observe"
)

func RunSchema() string                  { return engineeringRunSchema }
func TemplateQueueIndexesSchema() string { return engineeringTemplateQueueIndexesSchema }

// Service runs service checks on nodes.
type Service struct {
	DB             *sql.DB
	LegacyAppID    func() string
	ObserveService func() *observe.Service
}
