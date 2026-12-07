package platform

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"liveops/internal/legacycmdb"
	"liveops/internal/legacydelivery"
)

func (s *Server) enqueueNativeCMDB(ctx context.Context, app, actor string, body map[string]any) error {
	raw, e := json.Marshal(body)
	if e != nil {
		return e
	}
	_, e = s.DB.ExecContext(ctx, "INSERT INTO legacy_cmdb_push(app_id,actor,payload,destination) VALUES($1,$2,$3,'native')", app, actor, string(raw))
	return e
}
func (s *Server) deliverNativeCMDB(ctx context.Context) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var id int64
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT id,payload FROM legacy_cmdb_push WHERE destination='native' AND state='pending' ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&id, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var payload map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err = d.Decode(&payload); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, "SAVEPOINT native_cmdb"); err != nil {
		return false, err
	}
	state := "delivered"
	var reason any
	if err = legacycmdb.ReceiveMainData(ctx, tx, payload); err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		// Connection and transaction failures must be retried as a whole. Only
		// a rejected business payload is final for this queue entry.
		if !legacycmdb.IsBusinessError(err) {
			return false, err
		}
		if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT native_cmdb"); err != nil {
			return false, err
		}
		state, reason = "failed", "CMDB 主数据格式错误"
	}
	_, err = tx.ExecContext(ctx, "UPDATE legacy_cmdb_push SET state=$2,last_error=$3,started_at=transaction_timestamp(),finished_at=clock_timestamp() WHERE id=$1", id, state, reason)
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}
func (s *Server) processPackageWork(ctx context.Context) (bool, error) {
	expired, err := s.expireBasicJob(ctx)
	if err != nil {
		return false, err
	}
	packages, err := legacydelivery.ProcessPackageWork(ctx, s.DB, s.registryDeliveryOptions())
	if err != nil {
		return false, err
	}
	return expired || packages, nil
}
