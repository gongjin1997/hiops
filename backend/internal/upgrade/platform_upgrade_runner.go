package upgrade

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hiops/internal/store"
)

// ErrPreviousRestored is emitted only after the previous server passes readiness again.
var ErrPreviousRestored = errors.New("新进程未就绪，已恢复上一发行")

type PlatformUpgradeInstaller func(context.Context, Release) error

type queuedPlatformUpgrade struct {
	ID      string
	Token   string
	Release Release
	Started time.Time
}

// RunQueuedPlatformUpgrade serves an explicitly confirmed request from the
// installation's own supervisor. The supervisor holds a connection-level
// lease while running the local process handoff.
func RunQueuedPlatformUpgrade(ctx context.Context, db *sql.DB, install PlatformUpgradeInstaller) (bool, error) {
	if install == nil {
		return false, errors.New("没有配置本地升级执行器")
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	var lease bool
	if err = conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", upgradeLock+1).Scan(&lease); err != nil || !lease {
		return false, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(cleanup, "SELECT pg_advisory_unlock($1)", upgradeLock+1)
	}()
	job, resumed, err := claimPlatformUpgrade(ctx, conn)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	status := "success"
	message := "升级到 " + job.Release.Version
	if job.Release.Version == "" {
		message = "平台升级完成"
	}
	var installation string
	if !resumed {
		if err = install(ctx, job.Release); err != nil {
			status, message = "fail", "本地安装失败，需检查安装执行器日志"
			if errors.Is(err, ErrPreviousRestored) {
				message = ErrPreviousRestored.Error()
			}
		}
	}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	if status == "success" {
		err = conn.QueryRowContext(save, `SELECT id FROM upgrade_platform_installs
 WHERE digest=$1 AND schema_version=$2 AND registered>=$3 ORDER BY seq DESC LIMIT 1`, job.Release.BinaryDigest, job.Release.SchemaVersion, job.Started).Scan(&installation)
		if errors.Is(err, sql.ErrNoRows) {
			status, message = "fail", "本次执行没有新 Go 进程的匹配就绪回执"
		} else if err != nil {
			return true, err
		}
	}
	tx, saveErr := conn.BeginTx(save, nil)
	if saveErr != nil {
		return true, saveErr
	}
	defer tx.Rollback()
	_, saveErr = tx.ExecContext(save, `UPDATE upgrade_records
 SET status=$3,stage='end',message=$4,installation_id=nullif($5,''),run_token=NULL,updated_at=clock_timestamp(),finished_at=clock_timestamp()
 WHERE id=$1 AND run_token=$2 AND status='running'`, job.ID, job.Token, status, message, installation)
	if saveErr == nil {
		_, saveErr = tx.ExecContext(save, `INSERT INTO upgrade_events(upgrade_id,stage,status,actor,message)
 VALUES($1,'end',$2,'upgrader',$3)`, job.ID, status, message)
	}
	if saveErr == nil {
		saveErr = tx.Commit()
	}
	if saveErr != nil {
		return true, saveErr
	}
	if status == "fail" {
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return true, err
		}
		return true, errors.New(message)
	}
	return true, nil
}

func claimPlatformUpgrade(ctx context.Context, conn *sql.Conn) (queuedPlatformUpgrade, bool, error) {
	var job queuedPlatformUpgrade
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return job, false, err
	}
	defer tx.Rollback()
	var state string
	err = tx.QueryRowContext(ctx, `SELECT id,status,version,schema_version,bundle_digest,binary_digest,
 coalesce(run_started_at,clock_timestamp()),coalesce(run_token,'') FROM upgrade_records
 WHERE status IN ('queued','running') FOR UPDATE`).Scan(&job.ID, &state, &job.Release.Version, &job.Release.SchemaVersion,
		&job.Release.BundleDigest, &job.Release.BinaryDigest, &job.Started, &job.Token)
	if err != nil {
		return job, false, err
	}
	if state == "running" {
		return job, true, tx.Commit()
	}
	job.Token = store.UID()
	const message = "本地安装执行器已接收可信候选"
	err = tx.QueryRowContext(ctx, `UPDATE upgrade_records SET status='running',run_token=$2,
 run_started_at=clock_timestamp(),updated_at=clock_timestamp(),message=$3 WHERE id=$1 RETURNING run_started_at`, job.ID, job.Token, message).Scan(&job.Started)
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO upgrade_events(upgrade_id,stage,status,actor,message)
 VALUES($1,'install','running','upgrader',$2)`, job.ID, message)
	}
	if err == nil {
		err = tx.Commit()
	}
	return job, false, err
}
