package collect

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hiops/internal/audit"
)

var errCleanup = errors.New("收集文件清理未完成，已保留定位待重试")

// PurgeExpired runs from the existing retention worker. The control record
// survives a failed receipt or a missing transport job. Delete from S3 before
// forgetting the reference. A repeated DELETE returning 404 is also final.
func PurgeExpired(ctx context.Context, db *sql.DB, key string, now time.Time, limit int) error {
	if limit <= 0 {
		limit = 100
	}
	rows, err := db.QueryContext(ctx, `SELECT environment_id,job FROM ops_collection_objects
 WHERE expires_at<=$1 ORDER BY last_failure_at NULLS FIRST,expires_at,environment_id,job LIMIT $2`, now, limit)
	if err != nil {
		return err
	}
	type candidate struct{ env, job string }
	var items []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.env, &c.job); err != nil {
			rows.Close()
			return err
		}
		items = append(items, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var failure error
	for _, c := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := deleteExpired(ctx, db, key, c.env, c.job, now); err != nil {
			// Do not let a failing endpoint monopolize the next batch.
			// A failure to record priority still leaves the reference intact.
			_, _ = db.ExecContext(ctx, `UPDATE ops_collection_objects SET last_failure_at=clock_timestamp()
 WHERE environment_id=$1 AND job=$2 AND expires_at<=$3`, c.env, c.job, now)
			failure = errCleanup
		}
	}
	return failure
}

func deleteExpired(ctx context.Context, db *sql.DB, key, env, job string, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var l location
	var target, pin string
	err = tx.QueryRowContext(ctx, `SELECT target_id,store_id,store_revision,object_key,archive_pin FROM ops_collection_objects
 WHERE environment_id=$1 AND job=$2 AND expires_at<=$3 FOR UPDATE SKIP LOCKED`, env, job, now).Scan(&target, &l.ID, &l.Revision, &l.Object, &pin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if pin != l.pin(env, job, target) {
		return errCleanup
	}
	client, err := l.Resolve(ctx, tx, env, key)
	if err != nil {
		return err
	}
	if _, err = client.DeleteObject(ctx, client.DefaultBucket, l.Object); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM ops_collection_objects WHERE environment_id=$1 AND job=$2`, env, job); err != nil {
		return err
	}
	if err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: env, ActorType: "system", ActorID: "system", Action: "ops.file_collect.expire", ResourceType: "ops", ResourceID: target, Outcome: "success", Detail: map[string]any{"storeId": l.ID, "revision": l.Revision}}); err != nil {
		return err
	}
	return tx.Commit()
}
