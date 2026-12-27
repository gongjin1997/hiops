package audit

import (
	"context"
	"database/sql"
	"log"
	"slices"

	"github.com/lib/pq"
)

// RecordEnvBatch writes a batch of current environment events inside the
// caller's transaction. Legacy imports, backdated records and platform actions
// retain RecordEnv's conflict, partition creation and routing behavior.
func RecordEnvBatch(ctx context.Context, tx *sql.Tx, events []Event) error {
	if len(events) == 0 {
		return nil
	}
	if len(events) == 1 || slices.ContainsFunc(events, func(ev Event) bool {
		return ev.ProjectID == "" || IsPlatformAction(ev.Action) || ev.LegacyRef != "" || !ev.OccurredAt.IsZero()
	}) {
		for _, event := range events {
			if err := RecordEnv(ctx, tx, event); err != nil {
				return err
			}
		}
		return nil
	}
	columns := []string{"project_id", "occurred_at", "actor_type", "actor_id", "actor_name", "action", "resource_type", "resource_id", "outcome", "source_ip", "request_id", "detail", "signature", "sign_algorithm"}
	withKey := auditSignKeyIDColumnPresent.Load()
	if withKey {
		columns = append(columns, "sign_key_id")
	}
	stmt, err := tx.PrepareContext(ctx, pq.CopyIn("audit_env_events", columns...))
	if err != nil {
		return err
	}
	defer stmt.Close()
	// COPY can report a failure only at flush time. Publish no success log
	// before PostgreSQL has accepted every event.
	signer := activeSigner()
	var logs []string
	for _, event := range events {
		ev, detail, sig, alg, keyID := prepareEvent(ctx, "environment", event)
		values := []any{ev.ProjectID, ev.OccurredAt, ev.ActorType, ev.ActorID, ev.ActorName, ev.Action, ev.ResourceType, ev.ResourceID, ev.Outcome, ev.SourceIP, ev.RequestID, string(detail), sig, alg}
		if withKey {
			values = append(values, keyID)
		}
		if _, err = stmt.ExecContext(ctx, values...); err != nil {
			return err
		}
		if signer != nil {
			logs = append(logs, signer.FormatSignedAuditRecord(ev.OccurredAt, ev.ProjectID, ev.ActorID, ev.Action, ev.ResourceID))
		}
	}
	result, err := stmt.ExecContext(ctx)
	if err != nil {
		return err
	}
	if _, err = checkAuditRows(result, len(events), false); err != nil {
		return err
	}
	for _, record := range logs {
		log.Printf("security_audit %s", record)
	}
	return nil
}
