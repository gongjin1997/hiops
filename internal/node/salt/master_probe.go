package salt

import (
	"context"
	"database/sql"

	"hiops/internal/keyring"
)

// ProbeRegisteredMaster reads the selected environment's stored master.
// Callers supply the registered row ID and never a URL or credentials.
func ProbeRegisteredMaster(ctx context.Context, db *sql.DB, environment, key string, id, revision int64) (bool, error) {
	ok, err := CheckRegisteredMaster(ctx, db, environment, key, id, revision)
	if err != nil {
		return false, err
	}
	state := "fail"
	if ok {
		state = "ok"
	}
	res, err := db.ExecContext(ctx, "UPDATE node_salt_masters SET state=$3,running=$3 WHERE id=$1 AND revision=$2", id, revision, state)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return false, sql.ErrNoRows
	}
	return ok, err
}

// CheckRegisteredMaster tests only the saved identity at the requested
// revision. The console rechecks access before publishing the observation.
func CheckRegisteredMaster(ctx context.Context, db *sql.DB, environment, key string, id, revision int64) (bool, error) {
	var m masterProbe
	err := db.QueryRowContext(ctx, `SELECT id,revision,endpoint,host(address),username,
 coalesce(properties->>'authmodule','pam'),coalesce(properties->>'source'='api_v1',false),secret
 FROM node_salt_masters WHERE id=$1 AND revision=$2`, id, revision).
		Scan(&m.id, &m.revision, &m.endpoint, &m.ip, &m.user, &m.module, &m.v1, &m.secret)
	if err != nil {
		return false, err
	}
	pass, err := keyring.OpenCredential(key, keyring.SaltMasterOwner(environment, m.id, m.ip, m.v1), m.secret)
	if err != nil || pass == "" {
		if err == nil {
			return false, ErrSaltUpstream
		}
		return false, err
	}
	ok := masterOnline(ctx, m, pass)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return ok, nil
}
