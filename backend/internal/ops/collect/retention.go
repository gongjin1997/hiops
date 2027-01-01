package collect

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hiops/internal/audit"
	"hiops/internal/store"
)

var errCleanup = errors.New("收集文件清理未完成，已保留定位待重试")

// PurgeExpired runs from the existing retention worker. The control record
// survives a failed receipt or a missing transport job. Delete from S3 before
// forgetting the reference. A repeated DELETE returning 404 is also final.
func PurgeExpired(ctx context.Context, db *sql.DB, key string, now time.Time, limit int) error {
	if limit <= 0 {
		limit = 100
	}
	type candidate struct{ env, job string }
	items, err := store.Rows(ctx, db, func(row *sql.Rows, c *candidate) error {
		return row.Scan(&c.env, &c.job)
	}, `SELECT environment_id,job FROM ops_collection_objects
 WHERE expires_at<=$1 ORDER BY last_failure_at NULLS FIRST,expires_at,environment_id,job LIMIT $2`, now, limit)
	if err != nil {
		return err
	}
	var failure error
	// Rotate large archives between batches so they cannot delay smaller ones.
	for len(items) > 0 {
		c := items[0]
		items = items[1:]
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := deleteExpired(ctx, db, key, c.env, c.job, now)
		if err != nil {
			// Do not let a failing endpoint monopolize the next batch.
			// A failure to record priority still leaves the reference intact.
			_, _ = db.ExecContext(ctx, `UPDATE ops_collection_objects SET last_failure_at=clock_timestamp()
 WHERE environment_id=$1 AND job=$2 AND expires_at<=$3`, c.env, c.job, now)
			failure = errCleanup
		} else if more {
			items = append(items, c)
		}
	}
	return failure
}

func deleteExpired(ctx context.Context, db *sql.DB, key, env, job string, now time.Time) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var l location
	var target, pin string
	var count int64
	err = tx.QueryRowContext(ctx, `SELECT target_id,store_id,store_revision,object_key,archive_pin,reserved_parts FROM ops_collection_objects
 WHERE environment_id=$1 AND job=$2 AND expires_at<=$3 FOR UPDATE SKIP LOCKED`, env, job, now).Scan(&target, &l.ID, &l.Revision, &l.Object, &pin, &count)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if pin != l.pin(env, job, target) {
		return false, errCleanup
	}
	client, err := l.Resolve(ctx, tx, env, key)
	if err != nil {
		return false, err
	}
	// Stage the reference change first, so a refused database mutation
	// cannot orphan a still-live receipt. Roll back on failed S3 deletion.
	left := max(count-32, 0)
	if left > 0 {
		err = tx.QueryRowContext(ctx, `UPDATE ops_collection_objects SET reserved_parts=$3 WHERE environment_id=$1 AND job=$2 RETURNING target_id`, env, job, left).Scan(&target)
	} else {
		err = tx.QueryRowContext(ctx, `DELETE FROM ops_collection_objects WHERE environment_id=$1 AND job=$2 RETURNING target_id`, env, job).Scan(&target)
		if err == nil {
			err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: env, ActorType: "system", ActorID: "system", Action: "ops.file_collect.expire", ResourceType: "ops", ResourceID: target, Outcome: "success", Detail: map[string]any{"storeId": l.ID, "revision": l.Revision}})
		}
	}
	if err != nil {
		return false, err
	}
	for count > left {
		count--
		if err = client.Delete(ctx, l.part(count)); err != nil {
			return false, err
		}
	}
	return left > 0, tx.Commit()
}
