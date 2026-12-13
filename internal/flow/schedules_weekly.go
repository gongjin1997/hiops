package flow

// WeeklyScheduleSchema keeps the constraint name from v11. The v140 table
// rename left it intact, so the same ALTER also works on replay.
const WeeklyScheduleSchema = `
ALTER TABLE flow_schedules
 DROP CONSTRAINT project_schedules_kind_check,
 ADD CONSTRAINT project_schedules_kind_check CHECK (kind IN ('once','daily','weekly'));
`
