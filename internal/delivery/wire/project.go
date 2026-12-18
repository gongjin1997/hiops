package wire

import (
	"context"
	"database/sql"
	_ "embed"
)

//go:embed schema.sql
var ProjectSchema string

const LogSchema = "ALTER TABLE legacy_deploy_service_log ADD COLUMN deploy_level varchar(64);"

// SchedulePauseReasonSchema keeps why a project's schedule was paused next to the paused state
// (applied after the table renames, so it names delivery_project_schedules).
const SchedulePauseReasonSchema = `ALTER TABLE delivery_project_schedules ADD COLUMN IF NOT EXISTS pause_reason text NOT NULL DEFAULT '';`

func CreateProject(ctx context.Context, tx *sql.Tx, in Object, user string, track Object) (string, error) {
	id, err := NewID()
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO delivery_projects(id,name,version,env_config_path,type,stage,stage_status,status,created_by,created_time,last_updated_by,last_updated_time,description) VALUES($1,$2,$3,$4,$5,$6,$7,'create',$8,clock_timestamp(),$8,clock_timestamp(),$9)`, id, in["name"], in["version"], in["envConfigPath"], in["type"], in["stage"], in["stageStatus"], user, in["description"])
	if err != nil {
		return "", err
	}
	if track == nil {
		track = EmptyObj()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO delivery_project_progresses(id,global_param_from,global_param_to,deploy_preparation,deploy_state,deploy_check,deploy_option_track,operate_history,created_by,created_time,last_updated_by,last_updated_time) VALUES($1,'{}','{}','{}','{}','{}',$2,'[]',$3,clock_timestamp(),$3,clock_timestamp())`, id, Document(track), user)
	return id, err
}

func ProjectExists(ctx context.Context, tx *sql.Tx, name, id string) (bool, error) {
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "legacy-delivery-name/"+name); err != nil {
		return false, err
	}
	var yes bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM delivery_projects WHERE name=$1 AND id<>$2)", name, id).Scan(&yes)
	return yes, err
}
