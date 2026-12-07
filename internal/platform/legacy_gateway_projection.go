package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"liveops/internal/legacyruntime"
)

func (s *Server) projectLegacyRuntime(ctx context.Context, tx *sql.Tx, environment string, write func(appID string) error) error {
	if environment == s.legacyProject() {
		return write(s.legacyAppID())
	}
	if s.options.EnvironmentDSN == "" {
		return nil
	}
	_, namespace, err := prepareEnvironmentStorage(ctx, tx, environment)
	if err != nil {
		return err
	}
	return withEnvironmentTables(ctx, tx, namespace, func() error { return write(environment) })
}

func (s *Server) mirrorRule(ctx context.Context, tx *sql.Tx, environment, actor string, in gatewayInput) error {
	return s.projectLegacyRuntime(ctx, tx, environment, func(app string) error {
		now := time.Now().Format("2006-01-02 15:04:05")
		row := legacyruntime.LimitConfig{ID: in.ID, CreateDate: &now, CreateBy: &actor}
		var prior []byte
		err := tx.QueryRowContext(ctx, "SELECT payload FROM legacy_limit_config WHERE id=$1", in.ID).Scan(&prior)
		if err == nil {
			if err = json.Unmarshal(prior, &row); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		row.AppID = &app
		row.URL = &in.Path
		row.Method = &in.Method
		row.Description = &in.Name
		row.LastUpdateBy = &actor
		row.LastUpdateDate = &now
		return legacyruntime.WithTx(tx).SaveLimitConfig(ctx, row)
	})
}

func (s *Server) finishGatewayCall(ctx context.Context, environment, rule, call, method, path string, code, up int, delivered bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ms int64
	var at time.Time
	err = tx.QueryRowContext(ctx, `UPDATE gateway_calls
 SET ended_at=now(),status=$2,upstream_status=NULLIF($3,0),elapsed_ms=greatest(0,extract(epoch from clock_timestamp()-created_at)*1000)::bigint
 WHERE id=$1 AND project_id=$4 RETURNING elapsed_ms,ended_at`, call, code, up, environment).Scan(&ms, &at)
	if err != nil {
		return err
	}
	err = s.projectLegacyRuntime(ctx, tx, environment, func(_ string) error {
		status := "fail"
		if delivered {
			status = "success"
		}
		at = at.Local()
		created := at.Format("2006-01-02 15:04:05")
		summary := "HTTP " + strconv.Itoa(code)
		store := legacyruntime.WithTx(tx)
		_, err := store.SaveRequestData(ctx, legacyruntime.RequestData{
			DataID: call, APIID: &rule, Status: &status, CreateDate: &created,
			Method: &method, URL: &path, ResponseTime: &ms, Info: &summary,
		})
		if err != nil {
			return err
		}
		_, err = store.Observe(ctx, rule, call, status, &summary, at)
		return err
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}
