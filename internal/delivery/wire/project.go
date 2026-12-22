package wire

import (
	_ "embed"
)

//go:embed schema.sql
var ProjectSchema string

const LogSchema = "ALTER TABLE legacy_deploy_service_log ADD COLUMN deploy_level varchar(64);"

// SchedulePauseReasonSchema keeps why a project's schedule was paused next to the paused state
// (applied after the table renames, so it names delivery_project_schedules).
const SchedulePauseReasonSchema = `ALTER TABLE delivery_project_schedules ADD COLUMN IF NOT EXISTS pause_reason text NOT NULL DEFAULT '';`
