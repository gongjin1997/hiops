package configupdate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"hiops/internal/audit"
	"hiops/internal/configcenter"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// CanWrite is used before saving or preparing a run. Execution also locks
// the original principal and membership until the batch transaction ends.
func CanWrite(ctx context.Context, q iam.AuthzQueryer, env, actor string, execute bool) error {
	permissions := []string{perm.PermConfigItemWrite}
	if execute {
		permissions = append(permissions, perm.PermDeployStackExecute)
	}
	for _, p := range permissions {
		d, err := iam.Evaluate(ctx, q, iam.AuthzRequest{SubjectID: actor, EnvID: env, Permission: p, ScopeType: perm.ScopeEnvironment})
		if err != nil {
			return err
		}
		if !d.Allowed {
			return ErrPermission
		}
	}
	return nil
}

func lockAuthority(ctx context.Context, tx *sql.Tx, b Binding) error {
	var admin bool
	err := tx.QueryRowContext(ctx, `SELECT u.is_admin FROM iam_users u CROSS JOIN env_environments e
 WHERE u.id=$1 AND u.account_status='active' AND e.id=$2 FOR SHARE OF u,e NOWAIT`, b.Actor, b.Env).Scan(&admin)
	if err != nil {
		return ErrPermission
	}
	if !admin {
		var member bool
		if err := tx.QueryRowContext(ctx, `SELECT true FROM iam_memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE NOWAIT`, b.Env, b.Actor).Scan(&member); err != nil {
			return ErrPermission
		}
	}
	return CanWrite(ctx, tx, b.Env, b.Actor, true)
}

func checkToken(ctx context.Context, q iam.AuthzQueryer, actor, id string, lock bool) error {
	if id == "" {
		return nil
	}
	stmt := `SELECT true FROM iam_tokens WHERE id=$1 AND owner_type='user' AND owner_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp()`
	if lock {
		stmt += " FOR SHARE NOWAIT"
	}
	var active bool
	if err := q.QueryRowContext(ctx, stmt, id, actor).Scan(&active); err != nil {
		return ErrPermission
	}
	return nil
}

type rowError struct {
	index  int
	reason error
}

func (e rowError) Error() string {
	return fmt.Sprintf("第 %d 行：%s", e.index+1, e.reason.Error())
}

// Apply uses the caller's already locked kernel transaction. A failed row,
// history, audit, or receipt must abort the entire batch.
func Apply(ctx context.Context, tx *sql.Tx, key, namespace string, b Binding, input json.RawMessage, runID, stepID, targetID string) (int, error) {
	if err := lockAuthority(ctx, tx, b); err != nil {
		return 0, err
	}
	batch, err := open(key, b, input)
	if err != nil {
		return 0, err
	}
	if err := checkToken(ctx, tx, b.Actor, batch.TokenID, true); err != nil {
		return 0, err
	}
	rows := batch.Rows
	if namespace == "" || b.App == "" {
		return 0, ErrUnavailable
	}
	// Preserve every input and validate it before selecting the last occurrence.
	// A repeated PID receives one revision, one receipt count and the final value.
	last := make(map[string]int, len(rows))
	err = store.WithEnvironmentTables(ctx, tx, namespace, func() error {
		locked, err := configcenter.TryLockDeploymentConfigs(ctx, tx)
		if err != nil {
			return err
		}
		if !locked {
			return ErrConflict
		}
		targets, err := inspect(ctx, tx, b, rows, true)
		if err != nil {
			return err
		}
		for i, row := range rows {
			switch mismatch(row, targets[row.PID]) {
			case "":
				last[row.PID] = i
			case "revision":
				return rowError{i, ErrConflict}
			default:
				return rowError{i, ErrUnavailable}
			}
		}
		now := time.Now().UTC()
		for i, row := range rows {
			if last[row.PID] != i {
				continue
			}
			rev := row.Revision + 1
			result, err := tx.ExecContext(ctx, `UPDATE config_items SET payload=payload||jsonb_build_object(
 'value',$2::text,'updatedBy',$3::text,'updatedAt',$4::text,'lastUpdatedBy',$3::text,'lastUpdatedDate',$5::text)
 WHERE id=$1 AND sequence::text||':'||xmin::text=$6`, row.PID, row.Value, b.Actor, now.Format(time.RFC3339Nano), now.Format("2006-01-02 15:04:05"), row.Version)
			if err != nil {
				return err
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return rowError{i, ErrConflict}
			}
			// Match ordinary item history. Never copy an existing payload, secret
			// or an execution input into history, the receipt, or audit metadata.
			result, err = tx.ExecContext(ctx, `INSERT INTO config_item_histories(project_id,conf_id,environment,tag,revision,body,actor)
 SELECT $1,id,$1,$3,$4,jsonb_build_object('key',payload->>'key','sensitive',false,
 'description',coalesce(payload->>'description',payload->>'desc',''),'value',payload->'value'),$5
 FROM config_items WHERE id=$2`, b.Env, row.PID, row.ConfID, rev, b.Actor)
			if err != nil {
				return err
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return rowError{i, ErrConflict}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: b.Env, ActorType: "user", ActorID: b.Actor,
		Action: "deploy.config.update", ResourceType: "config", ResourceID: targetID, Outcome: "success",
		Detail: map[string]any{"runId": runID, "stepId": stepID, "count": len(last)}})
	if err != nil {
		return 0, err
	}
	return len(last), nil
}

// ValidateSnapshot prevents a retry from accepting an out-of-date batch.
func ValidateSnapshot(ctx context.Context, control, db *sql.DB, key string, b Binding, input json.RawMessage) error {
	batch, err := open(key, b, input)
	if err != nil {
		return err
	}
	if err := checkToken(ctx, control, b.Actor, batch.TokenID, false); err != nil {
		return err
	}
	rows := batch.Rows
	current, err := inspect(ctx, db, b, rows, false)
	if err != nil {
		return err
	}
	for i, row := range rows {
		if field := mismatch(row, current[row.PID]); field != "" {
			return fmt.Errorf("第 %d 行：%w", i+1, ErrConflict)
		}
	}
	return nil
}

// FailureMessage never returns driver diagnostics or input.
func FailureMessage(err error) string {
	var row rowError
	if errors.As(err, &row) {
		return row.Error()
	}
	for _, safe := range []error{ErrPermission, ErrConflict, ErrUnavailable} {
		if errors.Is(err, safe) {
			return safe.Error()
		}
	}
	return "配置更新未完成，整批已回滚"
}
