package site

import (
	"cmp"
	"context"
	"database/sql"

	"hiops/internal/audit"
)

func recordSiteAudit(ctx context.Context, tx *sql.Tx, envID, actorID, actorName, actorType, action, resID string, detail map[string]any) error {
	return audit.RecordEnv(ctx, tx, audit.Event{
		ProjectID: envID, ActorID: actorID, ActorName: actorName, ActorType: cmp.Or(actorType, "user"),
		Action: action, ResourceType: "site_plan", ResourceID: resID, Detail: detail,
	})
}
