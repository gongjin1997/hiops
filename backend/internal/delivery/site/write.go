package site

import (
	"cmp"
	"context"
	"database/sql"
	"errors"

	"hiops/internal/audit"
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

func recordSiteAudit(ctx context.Context, tx *sql.Tx, envID, actorID, actorName, actorType, action, resID string, detail map[string]any) error {
	return audit.RecordEnv(ctx, tx, audit.Event{
		ProjectID: envID, ActorID: actorID, ActorName: actorName, ActorType: cmp.Or(actorType, "user"),
		Action: action, ResourceType: "site_plan", ResourceID: resID, Detail: detail,
	})
}
