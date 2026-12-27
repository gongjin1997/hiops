package parameter

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	hiopsstore "hiops/internal/store"
)

// The environment database has already committed. Bound post-commit calls
// independently of client disconnects and never log values or driver text.
const recordTimeout = 5 * time.Second

func actorDisplayName(actor httpx.Actor) string {
	if s := strings.TrimSpace(actor.Name); s != "" {
		return s
	}
	if s := strings.TrimSpace(actor.Username); s != "" {
		return s
	}
	return actor.ID
}

func writeHistory(ctx context.Context, db *sql.DB, items []ParamHistoryItem) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := InsertHistoryTx(ctx, tx, items); err != nil {
		return err
	}
	return tx.Commit()
}

// InsertHistoryTx stores one batch in the caller's transaction. It assigns
// IDs and replaces sensitive fields in place before encoding any values.
func InsertHistoryTx(ctx context.Context, tx *sql.Tx, items []ParamHistoryItem) error {
	if len(items) == 0 {
		return nil
	}
	for i := range items {
		item := &items[i]
		if item.ID == "" {
			item.ID = hiopsstore.UID()
		}
		if !item.Sensitive {
			continue
		}
		if item.OldValue != "" {
			item.OldValue = redactedSecretLabel
		}
		if item.NewValue != "" {
			item.NewValue = redactedSecretLabel
		}
	}
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO delivery_param_history(
 id,environment_id,category,scope,service_name,param_key,action,old_value,new_value,sensitive,description,actor_id,actor_name,created_at)
 SELECT id,"envId",category,scope,coalesce("serviceName",''),"paramKey",action,coalesce("oldValue",''),
 coalesce("newValue",''),sensitive,coalesce(description,''),coalesce("actorId",''),coalesce("actorName",''),clock_timestamp()
 FROM jsonb_to_recordset($1::jsonb) AS p(id text,"envId" text,category text,scope text,"serviceName" text,"paramKey" text,
 action text,"oldValue" text,"newValue" text,sensitive boolean,description text,"actorId" text,"actorName" text)`, string(data))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != int64(len(items)) {
		return errors.New("参数历史写入条数与请求不符")
	}
	return nil
}

// Record the audit event even if the separate history transaction failed.
// An unavailable ledger must not turn a committed write into a retry.
func (a API) recordEvent(ctx context.Context, project string, actor httpx.Actor, action, resourceID string, detail map[string]any, history ...ParamHistoryItem) {
	if a.ControlDB == nil {
		return
	}
	if len(history) > 0 {
		name := actorDisplayName(actor)
		for i := range history {
			history[i].EnvID, history[i].ActorID, history[i].ActorName = project, actor.ID, name
		}
		if err := writeHistory(ctx, a.ControlDB, history); err != nil {
			log.Printf("delivery param history not recorded: env=%s category=%s count=%d (type=%T)", project, history[0].Category, len(history), err)
			detail["historyRecorded"] = false
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	actorName := strings.TrimSpace(actor.Name)
	if actorName == "" {
		actorName = actor.Username
	}
	if err := audit.RecordEnv(ctx, a.ControlDB, audit.Event{
		ProjectID: project, ActorType: actor.SubjectType, ActorID: actor.ID, ActorName: actorName, Action: action,
		ResourceType: "delivery.param", ResourceID: resourceID, Outcome: "success", Detail: detail,
	}); err != nil {
		log.Printf("delivery param audit not recorded: env=%s action=%s (type=%T)", project, action, err)
	}
}
