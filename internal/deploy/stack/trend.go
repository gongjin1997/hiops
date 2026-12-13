package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
)

// VisitRunsTx reads only independent model and group stacks in the scoped
// schema. dp_stack_v1 is a display copy of a kernel execution. A group's
// groupId identifies its definition; on a model it identifies its parent run.
func VisitRunsTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, visit func(r execution.TrendRecord, start, end string)) error {
	// Compare the date prefix before parsing the supported timestamps. Include
	// the adjacent UTC dates for RFC3339 offsets. Never cast arbitrary JSON.
	rows, err := tx.QueryContext(ctx, `WITH stacks AS (
 SELECT 'stack' AS kind,id,payload FROM deploy_stacks WHERE family=$1
 AND COALESCE(payload->>'parentId','')='' AND COALESCE(payload->>'groupId','')=''
 UNION ALL SELECT 'group',id,payload FROM deploy_run_group_stacks
 )
 SELECT kind,id,COALESCE(stamp,''),CASE WHEN payload->>'manualIntervention'='true' THEN 'manual_intervention'
 ELSE COALESCE(payload->>'status','') END,
 COALESCE(payload->>'jobName',payload->>'amName',payload->>'groupName',id),
 COALESCE(payload->>'amName',payload->>'groupName',payload->>'appId',''),
 COALESCE(payload->>'targetEnvironment',''),COALESCE(payload->>'createBy',''),
 COALESCE(payload->>'endDate',payload->>'endTime',''),COALESCE(payload->>'changePlanId','')
 FROM stacks CROSS JOIN LATERAL (SELECT btrim(COALESCE(NULLIF(payload->>'createDate',''),payload->>'createTime')) AS stamp) t
 WHERE ($4 OR left(stamp,10)>=$2) AND ($5 OR left(stamp,10)<=$3)`, contract.ModelJobFamily,
		w.From.UTC().AddDate(0, 0, -1).Format(time.DateOnly), w.Until.UTC().AddDate(0, 0, 1).Format(time.DateOnly), w.From.IsZero(), w.Until.Year() >= 9999)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r execution.TrendRecord
		var start, end, change string
		if err := rows.Scan(&r.Kind, &r.ID, &start, &r.Status, &r.Name, &r.Object, &r.Environment, &r.Actor, &end, &change); err != nil {
			return err
		}
		r.Summary = "单模板堆栈"
		if r.Kind == "group" {
			r.Summary = "运行组堆栈"
		}
		if change != "" {
			r.Summary += " (变更 " + change + ")"
		}
		visit(r, start, end)
	}
	return rows.Err()
}

// ReadExecutionDetailTx also resolves jobs nested in a larger execution.
func ReadExecutionDetailTx(ctx context.Context, tx *sql.Tx, id string) (execution.RecordDetail, error) {
	var result execution.RecordDetail
	var raw json.RawMessage
	err := tx.QueryRowContext(ctx, `SELECT family,payload FROM deploy_stacks WHERE family=$2 AND id=$1
 UNION ALL SELECT $3,payload FROM deploy_run_group_stacks WHERE id=$1 LIMIT 1`, id, contract.ModelJobFamily, contract.ModelGroupJobFamily).Scan(&result.Family, &raw)
	if err != nil {
		return result, err
	}
	if err = json.Unmarshal(raw, &result.Fields); err != nil {
		return result, err
	}
	result.Status, _ = result.Fields["status"].(string)
	if result.Fields["manualIntervention"] == true || result.Fields["manualIntervention"] == "true" {
		result.Status = execution.StatusManualIntervention
	}
	return result, nil
}
