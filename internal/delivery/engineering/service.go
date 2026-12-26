package engineering

import (
	"database/sql"

	"hiops/internal/observe"
)

const (
	EngineeringTemplateQueueSchema = engineeringTemplateQueueSchema
	ValidationSnapshotSchema       = engineeringValidationSnapshotSchema
)

func RunSchema() string                  { return engineeringRunSchema }
func TemplateQueueIndexesSchema() string { return engineeringTemplateQueueIndexesSchema }

// Service serves the node service checks and the records of the retired delivery engineering runs.
type Service struct {
	DB             *sql.DB
	LegacyAppID    func() string
	ObserveService func() *observe.Service
}
