package environment

import (
	"context"
	"database/sql"
	"errors"
	auditpkg "hiops/internal/audit"
	"hiops/internal/store"
	"strconv"
	"time"
)

const legacyMaintenanceSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `maintenance_windows (
 environment_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 job text NOT NULL CHECK(job IN ('operation-log','parameter-archives')),
 last_window date NOT NULL,
 removed bigint NOT NULL DEFAULT 0,
 completed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(environment_id,job));`

type MaintenanceOptions struct {
	Zone          *time.Location
	LogDays       int
	ArchiveMonths int
	LogDaysSet    bool
}

func ParseMaintenanceOptions(zone, logDays, archiveMonths string) (MaintenanceOptions, error) {
	o := MaintenanceOptions{Zone: time.Local}
	var e error
	if zone != "" {
		o.Zone, e = time.LoadLocation(zone)
		if e != nil {
			return o, errors.New("定时维护时区无效")
		}
	}
	if logDays != "" {
		o.LogDays, e = strconv.Atoi(logDays)
		if e != nil || o.LogDays < 0 || o.LogDays > 36500 {
			return o, errors.New("操作日志保留天数须介于 0 和 36500 之间")
		}
		o.LogDaysSet = true
	}
	if archiveMonths != "" {
		o.ArchiveMonths, e = strconv.Atoi(archiveMonths)
		if e != nil || o.ArchiveMonths < 0 || o.ArchiveMonths > 1200 {
			return o, errors.New("工程参数历史保留月数须介于 0 和 1200 之间")
		}
	}
	return o, nil
}

func (s *Service) ProcessLegacyMaintenance(ctx context.Context) (bool, error) {
	return s.MaintainLegacyDataAt(ctx, time.Now())
}

func (s *Service) MaintainLegacyDataAt(ctx context.Context, now time.Time) (bool, error) {
	config := s.Maintenance
	if rt, presence, err := ReadRuntimeSettings(ctx, s.DB); err == nil {
		if presence.MaintenanceTimezone {
			if loc, lErr := time.LoadLocation(rt.MaintenanceTimezone); lErr == nil {
				config.Zone = loc
			}
		}
		if presence.OperationLogDays {
			config.LogDays = rt.OperationLogDays
			config.LogDaysSet = true
		}
		if presence.ParameterArchiveMonths {
			config.ArchiveMonths = rt.ParameterArchiveMonths
		}
	}
	zone := config.Zone
	if zone == nil {
		if loc, err := time.LoadLocation(DefaultMaintenanceTimezone); err == nil {
			zone = loc
		} else {
			zone = time.Local
		}
	}
	now = now.In(zone)
	done := false
	// The old system's daily cutoff compares calendar dates, not 24-hour intervals.
	if s.IsRoot || (s.RootLegacyProject != nil && s.LegacyProject() == s.RootLegacyProject()) {
		date := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, zone)
		trigger := time.Date(now.Year(), now.Month(), now.Day(), 2, 59, 0, 0, zone)
		if now.Before(trigger) {
			date = date.AddDate(0, 0, -1)
		}
		ok, e := s.claimDailyAuditRetentionWindow(ctx, date, now)
		if e != nil {
			return false, e
		}
		done = ok
	}
	// This monthly task is disabled in the original installed profile.
	if config.ArchiveMonths > 0 {
		window := time.Date(now.Year(), now.Month(), 1, 1, 0, 0, 0, zone)
		if now.Before(window) {
			window = window.AddDate(0, -1, 0)
		}
		cutoff := window.AddDate(0, -config.ArchiveMonths, 0).UnixMilli()
		ok, e := s.executeMaintenanceWindow(ctx, "parameter-archives", window, `DELETE FROM delivery_parameter_versions WHERE version_tag='project' AND version_time<$1`, cutoff)
		if e != nil {
			return done, e
		}
		done = done || ok
	}
	return done, nil
}

func (s *Service) claimDailyAuditRetentionWindow(ctx context.Context, window, now time.Time) (bool, error) {
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	scope, date := s.LegacyProject(), window.Format("2006-01-02")
	var claimed string
	e = tx.QueryRowContext(ctx, `INSERT INTO env_maintenance_windows(environment_id,job,last_window) VALUES($1,$2,$3)
 ON CONFLICT(environment_id,job) DO UPDATE SET last_window=excluded.last_window WHERE env_maintenance_windows.last_window<excluded.last_window RETURNING job`, scope, "operation-log", date).Scan(&claimed)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if e = tx.Commit(); e != nil {
		return false, e
	}
	auditDays := ReadAuditRetentionDays(ctx, s.DB)
	purged, pErr := auditpkg.PurgeExpiredAuditPartitions(ctx, s.DB, auditDays, window)
	if pErr != nil {
		return false, pErr
	}
	var removed int64
	for _, rec := range purged.Records {
		removed += rec.RowCount
	}
	_, _ = s.DB.ExecContext(ctx, "UPDATE env_maintenance_windows SET removed=$3,completed_at=clock_timestamp() WHERE environment_id=$1 AND job=$2", scope, "operation-log", removed)
	return true, nil
}

func (s *Service) executeMaintenanceWindow(ctx context.Context, task string, window time.Time, query string, cutoff any) (bool, error) {
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	scope, date := s.LegacyProject(), window.Format("2006-01-02")
	var claimed string
	e = tx.QueryRowContext(ctx, `INSERT INTO env_maintenance_windows(environment_id,job,last_window) VALUES($1,$2,$3)
 ON CONFLICT(environment_id,job) DO UPDATE SET last_window=excluded.last_window WHERE env_maintenance_windows.last_window<excluded.last_window RETURNING job`, scope, task, date).Scan(&claimed)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	var result sql.Result
	e = s.withEnvTables(ctx, tx, scope, false, func() error {
		var execErr error
		result, execErr = tx.ExecContext(ctx, query, cutoff)
		return execErr
	})
	if e != nil {
		return false, e
	}
	n, e := result.RowsAffected()
	if e != nil {
		return false, e
	}
	if _, e = tx.ExecContext(ctx, "UPDATE env_maintenance_windows SET removed=$3,completed_at=clock_timestamp() WHERE environment_id=$1 AND job=$2", scope, task, n); e != nil {
		return false, e
	}
	return true, tx.Commit()
}
