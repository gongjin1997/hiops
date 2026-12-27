package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/lib/pq"
)

// Global Lock Order (方案 6.7 / P5-15 / 业务评审第八节):
//
// EVERY execution-kernel database transaction MUST acquire locks strictly in this
// single canonical order — step executors MUST NOT acquire locks directly:
//
//   Level 0: Delivery project row (delivery_v2_projects row FOR UPDATE, when invoked by delivery workflow)
//   Level 1: Execution run lock (per-execution advisory lock / exec_runs row FOR UPDATE)
//   Level 2: Service-instance target locks (exec_target_locks rows sorted by (environment_id, service_name, target_key))
//   Level 3: Node agent rows (node_agents rows sorted by id via FOR SHARE)
//
// Template definition writes use a completely independent advisory lock key
// ("hiops:template:write:<env>:<modelID>") so saving/editing templates NEVER contends
// with advancing executions.

var (
	// ErrTargetLocked is returned when another unfinished execution already owns
	// the target lock for (environment_id, service_name, target_key).
	ErrTargetLocked = errors.New("同一服务实例已有未结束的执行任务")
)

// TargetLockConflict provides details on which existing run holds a conflicting lock.
type TargetLockConflict struct {
	ServiceName string
	TargetKey   string
	HolderRunID string
	OwnerKind   string
}

func (c TargetLockConflict) Error() string {
	if c.HolderRunID == "" {
		return fmt.Sprintf("服务实例 %s@%s 的占用状态已变化，请重试", c.ServiceName, c.TargetKey)
	}
	return fmt.Sprintf("服务实例 %s@%s 正由执行 %s（%s）占用，请等待完成后再提交", c.ServiceName, c.TargetKey, c.HolderRunID, c.OwnerKind)
}

func (c TargetLockConflict) Unwrap() error { return ErrTargetLocked }

func runLockName(envID, runID string) string {
	return "hiops:exec:run:" + strings.TrimSpace(envID) + ":" + strings.TrimSpace(runID)
}

// LockRunTx acquires the Level-1 per-execution transaction advisory lock.
// Runs in the same environment proceed concurrently under distinct run IDs (问题 29).
func LockRunTx(ctx context.Context, tx *sql.Tx, envID, runID string) error {
	_, err := tx.ExecContext(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		runLockName(envID, runID),
	)
	return err
}

// A scheduler or a caller already holding project locks must never queue
// behind a run whose terminal callbacks may need the same project.
func tryLockRunTx(ctx context.Context, tx *sql.Tx, envID, runID string) (bool, error) {
	var locked bool
	err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, runLockName(envID, runID)).Scan(&locked)
	return locked, err
}

// NormalizeTargetLocks deduplicates and sorts TargetLockKeys deterministically
// so multi-target admission transactions never deadlock on exec_target_locks.
func NormalizeTargetLocks(keys []TargetLockKey) []TargetLockKey {
	seen := make(map[TargetLockKey]struct{}, len(keys))
	out := make([]TargetLockKey, 0, len(keys))
	for _, k := range keys {
		k.EnvID = strings.TrimSpace(k.EnvID)
		k.ServiceName = strings.TrimSpace(k.ServiceName)
		k.TargetKey = strings.TrimSpace(k.TargetKey)
		if k.EnvID == "" || k.ServiceName == "" || k.TargetKey == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EnvID != out[j].EnvID {
			return out[i].EnvID < out[j].EnvID
		}
		if out[i].ServiceName != out[j].ServiceName {
			return out[i].ServiceName < out[j].ServiceName
		}
		return out[i].TargetKey < out[j].TargetKey
	})
	return out
}

// AcquireTargetLocksTx acquires Level-2 service-instance target locks inside the
// admission transaction using exec_target_locks PRIMARY KEY uniqueness.
// Returns TargetLockConflict (wrapping ErrTargetLocked) if any target is held by another run.
func AcquireTargetLocksTx(ctx context.Context, tx *sql.Tx, runID, ownerKind string, keys []TargetLockKey) error {
	sorted := NormalizeTargetLocks(keys)
	if len(sorted) == 0 {
		return nil
	}
	if ownerKind == "" {
		ownerKind = "kernel"
	}
	// One INSERT ... ON CONFLICT DO NOTHING is already atomic for one
	// instance. Avoid two savepoint round trips on the common single host path.
	if len(sorted) == 1 {
		return insertTargetLocksTx(ctx, tx, runID, ownerKind, sorted)
	}
	// A single savepoint keeps the whole batch atomic even when the caller
	// handles a business conflict and continues using the outer transaction.
	if _, err := tx.ExecContext(ctx, `SAVEPOINT exec_lock_acquire`); err != nil {
		return err
	}
	err := insertTargetLocksTx(ctx, tx, runID, ownerKind, sorted)
	if err != nil {
		if _, rollbackErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT exec_lock_acquire`); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
	}
	if _, releaseErr := tx.ExecContext(ctx, `RELEASE SAVEPOINT exec_lock_acquire`); releaseErr != nil {
		return errors.Join(err, releaseErr)
	}
	return err
}

func insertTargetLocksTx(ctx context.Context, tx *sql.Tx, runID, ownerKind string, sorted []TargetLockKey) error {
	envs := make([]string, len(sorted))
	services := make([]string, len(sorted))
	targets := make([]string, len(sorted))
	for i, k := range sorted {
		envs[i], services[i], targets[i] = k.EnvID, k.ServiceName, k.TargetKey
	}
	// Preserve Go's canonical lock order independently of database collation.
	const requested = `unnest($1::text[], $2::text[], $3::text[]) WITH ORDINALITY AS k(environment_id, service_name, target_key, ord)`
	args := []any{pq.Array(envs), pq.Array(services), pq.Array(targets), runID}
	res, err := tx.ExecContext(ctx, `INSERT INTO exec_target_locks(environment_id, service_name, target_key, run_id, owner_kind)
 SELECT environment_id, service_name, target_key, $4, $5 FROM `+requested+`
 ORDER BY k.ord ON CONFLICT (environment_id, service_name, target_key) DO NOTHING`, append(args, ownerKind)...)
	if err != nil {
		return err
	}
	inserted, err := res.RowsAffected()
	if err != nil || inserted == int64(len(sorted)) {
		return err
	}
	// Under READ COMMITTED an INSERT can wait for another run whose row was
	// invisible at statement start. Inspect it with a fresh statement snapshot.
	// A lock already held by this run is valid. A concurrent release is not
	// ownership: keep the conflict even if its holder has since disappeared.
	var conflict TargetLockConflict
	err = tx.QueryRowContext(ctx, `SELECT k.service_name, k.target_key, coalesce(l.run_id,''), coalesce(l.owner_kind,'')
 FROM `+requested+` LEFT JOIN exec_target_locks l USING (environment_id, service_name, target_key)
 WHERE l.run_id IS DISTINCT FROM $4 ORDER BY k.ord LIMIT 1`, args...).Scan(
		&conflict.ServiceName, &conflict.TargetKey, &conflict.HolderRunID, &conflict.OwnerKind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return conflict
}

// ReleaseTargetLocksTx deletes all exec_target_locks owned by runID.
func ReleaseTargetLocksTx(ctx context.Context, tx *sql.Tx, runID string) error {
	// The DELETE and the count see the same statement snapshot, including
	// previous releases on cancellation. An empty lock set is valid.
	var complete bool
	err := tx.QueryRowContext(ctx, `WITH released AS (
 DELETE FROM exec_target_locks WHERE run_id=$1 RETURNING 1
 ) SELECT (SELECT count(*) FROM released)=(SELECT count(*) FROM exec_target_locks WHERE run_id=$1)`, strings.TrimSpace(runID)).Scan(&complete)
	if err != nil {
		return err
	}
	if !complete {
		return errors.New("未能释放全部执行目标锁")
	}
	return nil
}
