package configupdate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"hiops/internal/audit"
	"hiops/internal/configcenter"
	"hiops/internal/execution"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"

	"github.com/lib/pq"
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
		if err := tx.QueryRowContext(ctx, `SELECT true FROM iam_memberships WHERE environment_id=$1 AND user_id=$2 FOR SHARE NOWAIT`, b.Env, b.Actor).Scan(&member); err != nil {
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

func (e rowError) Error() string { return fmt.Sprintf("第 %d 行：%s", e.index+1, e.reason) }

// Apply 在执行引擎的事务里改完一批配置项，写历史和审计，只返回处理数、写入数和明确登记的参数名。
func Apply(ctx context.Context, tx *sql.Tx, key string, b Binding, input json.RawMessage, runID, stepID, targetID string) (execution.ConfigChanges, error) {
	if err := lockAuthority(ctx, tx, b); err != nil {
		return execution.ConfigChanges{}, err
	}
	batch, err := open(key, b, input)
	if err != nil {
		return execution.ConfigChanges{}, err
	}
	if err = checkToken(ctx, tx, b.Actor, batch.TokenID, true); err != nil {
		return execution.ConfigChanges{}, err
	}
	result := execution.ConfigChanges{Count: len(batch.Rows)}
	if err = applyRows(ctx, tx, b, batch, &result); err != nil {
		return execution.ConfigChanges{}, err
	}
	return result, audit.RecordEnv(ctx, tx, audit.Event{ProjectID: b.Env, ActorType: "user", ActorID: b.Actor,
		Action: "deploy.config.update", ResourceType: "config", ResourceID: targetID, Outcome: "success",
		Detail: map[string]any{"runId": runID, "stepId": stepID, "count": result.Count, "changed": result.Changed}})
}

func applyRows(ctx context.Context, tx *sql.Tx, b Binding, batch batch, result *execution.ConfigChanges) error {
	ids := make([]string, 0, len(batch.Rows))
	if err := configcenter.LockChanges(ctx, tx, b.Env); err != nil {
		return err
	}
	now, err := current(ctx, tx, b.Env, batch.Rows, true)
	var busy *pq.Error
	if errors.As(err, &busy) && busy.Code == "55P03" {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	for i, problem := range verify(batch.Rows, now) {
		if problem != nil {
			return rowError{i, problem}
		}
	}
	for i, row := range batch.Rows {
		id := row.ItemID
		if row.Parameter != "" {
			result.ParameterNames = append(result.ParameterNames, row.Parameter)
			if now[i].ID != "" {
				continue
			}
			id, err = configcenter.RegisterParameter(ctx, tx, b.Env, row.Parameter, row.Value, b.Actor)
			if errors.Is(err, sql.ErrNoRows) {
				return rowError{i, ErrConflict}
			}
		} else {
			err = configcenter.UpdateValue(ctx, tx, b.Env, id, row.Value, b.Actor)
		}
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	result.Changed = len(ids)
	return configcenter.KeepRevision(ctx, tx, b.Env, ids...)
}

// ValidateSnapshot 在重试前核对这一批还能不能执行。
func ValidateSnapshot(ctx context.Context, db *sql.DB, key string, b Binding, input json.RawMessage) error {
	batch, err := open(key, b, input)
	if err != nil {
		return err
	}
	if err = checkToken(ctx, db, b.Actor, batch.TokenID, false); err != nil {
		return err
	}
	now, err := current(ctx, db, b.Env, batch.Rows, false)
	if err != nil {
		return err
	}
	return errors.Join(verify(batch.Rows, now)...)
}

// FailureMessage 是执行记录里的失败原因，不带数据库报错和配置内容。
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
