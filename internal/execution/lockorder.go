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
//   Level 2: Service-instance target locks (exec_target_locks rows sorted by (env_id, service_name, target_key))
//   Level 3: Node agent rows (node_agents rows sorted by id via FOR SHARE)
//
// Template definition writes use a completely independent advisory lock key
// ("hiops:template:write:<env>:<modelID>") so saving/editing templates NEVER contends
// with advancing executions.

var (
	// ErrTargetLocked is returned when another unfinished execution already owns
	// the target lock for (env_id, service_name, target_key).
	ErrTargetLocked = errors.New("同一服务实例已有未结束的执行任务")
)

// TargetLockConflict provides details on which existing run holds a conflicting lock.
type TargetLockConflict struct {
	EnvID       string
	ServiceName string
	TargetKey   string
	HolderRunID string
	OwnerKind   string
}

func (c TargetLockConflict) Error() string {
	return fmt.Sprintf("服务实例 %s@%s 正由执行 %s（%s）占用，请等待完成后再提交", c.ServiceName, c.TargetKey, c.HolderRunID, c.OwnerKind)
}

func (c TargetLockConflict) Unwrap() error { return ErrTargetLocked }

// LockRunTx acquires the Level-1 per-execution transaction advisory lock.
// Runs in the same environment proceed concurrently under distinct run IDs (问题 29).
func LockRunTx(ctx context.Context, tx *sql.Tx, envID, runID string) error {
	_, err := tx.ExecContext(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"hiops:exec:run:"+strings.TrimSpace(envID)+":"+strings.TrimSpace(runID),
	)
	return err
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
	for _, k := range sorted {
		// Use SAVEPOINT per insert so a unique violation can inspect the holder cleanly
		// without aborting the outer transaction before returning a clear business conflict.
		if _, err := tx.ExecContext(ctx, `SAVEPOINT exec_lock_acquire`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO exec_target_locks(env_id, service_name, target_key, run_id, owner_kind)
 VALUES($1, $2, $3, $4, $5)`, k.EnvID, k.ServiceName, k.TargetKey, runID, ownerKind)
		if err != nil {
			_, _ = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT exec_lock_acquire`)
			var pqErr *pq.Error
			if errors.As(err, &pqErr) && pqErr.Code == "23505" {
				var holder, holderKind string
				_ = tx.QueryRowContext(ctx, `SELECT run_id, owner_kind FROM exec_target_locks
 WHERE env_id=$1 AND service_name=$2 AND target_key=$3`, k.EnvID, k.ServiceName, k.TargetKey).Scan(&holder, &holderKind)
				if holder == runID {
					continue
				}
				return TargetLockConflict{
					EnvID:       k.EnvID,
					ServiceName: k.ServiceName,
					TargetKey:   k.TargetKey,
					HolderRunID: holder,
					OwnerKind:   holderKind,
				}
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT exec_lock_acquire`); err != nil {
			return err
		}
	}
	return nil
}

// ReleaseTargetLocksTx deletes all exec_target_locks owned by runID.
func ReleaseTargetLocksTx(ctx context.Context, tx *sql.Tx, runID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM exec_target_locks WHERE run_id=$1`, strings.TrimSpace(runID))
	return err
}
