package audit

import (
	"context"
	"database/sql"
	"log"
	"slices"
	"strings"

	"hiops/internal/store"
)

// RecordEnvBatch writes a batch of current environment events inside the
// caller's transaction. Backdated records and platform actions
// use RecordEnv's partition creation and routing.
func RecordEnvBatch(ctx context.Context, tx *sql.Tx, events []Event) error {
	if len(events) == 0 {
		return nil
	}
	if len(events) == 1 || slices.ContainsFunc(events, func(ev Event) bool {
		return ev.ProjectID == "" || IsPlatformAction(ev.Action) || !ev.OccurredAt.IsZero()
	}) {
		for _, event := range events {
			if err := RecordEnv(ctx, tx, event); err != nil {
				return err
			}
		}
		return nil
	}
	columns := strings.Split(auditColumns+",environment_id", ",")
	// COPY can report a failure only at flush time. Publish no success log
	// before PostgreSQL has accepted every event.
	signer := activeSigner()
	var logs []string
	err := store.CopyRows(ctx, tx, "audit_env_events", columns, events, func(_ int, event Event) ([]any, error) {
		ev, values, err := prepareEvent(ctx, "environment", event)
		if err != nil {
			return nil, err
		}
		if signer != nil {
			logs = append(logs, signer.FormatSignedAuditRecord(ev.OccurredAt, ev.ProjectID, ev.ActorID, ev.Action, ev.ResourceID))
		}
		return values, nil
	})
	if err != nil {
		return err
	}
	for _, record := range logs {
		log.Printf("security_audit %s", record)
	}
	return nil
}
