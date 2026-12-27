package site

import (
	"context"
	"database/sql"
	"errors"

	"hiops/internal/audit"
	"hiops/internal/store"
)

func requireSiteWrite(result sql.Result, err error) error {
	return requireSiteWrites(result, err, 1)
}

func requireSiteWrites(result sql.Result, err error, expected int) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != int64(expected) {
		return errors.New("现场变更未完整写入")
	}
	return nil
}

func recordSiteAudit(ctx context.Context, db audit.DBExec, envID, actorID, actorName, actorType, action, resID string, detail map[string]any) error {
	if actorType == "" || actorType == store.SubjectTypePersonalToken {
		if actorType == store.SubjectTypePersonalToken {
			if detail == nil {
				detail = map[string]any{}
			}
			detail["authSubjectType"] = store.SubjectTypePersonalToken
		}
		actorType = "user"
	}
	return audit.RecordEnv(ctx, db, audit.Event{
		ProjectID:    envID,
		ActorType:    actorType,
		ActorID:      actorID,
		ActorName:    actorName,
		Action:       action,
		ResourceType: "site_plan",
		ResourceID:   resID,
		Outcome:      "success",
		Detail:       detail,
	})
}
