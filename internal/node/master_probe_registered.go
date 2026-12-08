package node

import (
	"context"
	"database/sql"
	"strconv"

	"hiops/internal/objectstore"
	"hiops/internal/store"
)

// ProbeRegisteredMaster reads the selected environment's stored master.
// Callers supply the registered row ID and never a URL or credentials.
func ProbeRegisteredMaster(ctx context.Context, db *sql.DB, environment, key string, id, revision int64) (bool, error) {
	var m masterProbe
	err := db.QueryRowContext(ctx, `SELECT id,revision,endpoint,host(address),username,
 coalesce(properties->>'authmodule','pam'),secret FROM `+store.LegacyTablePrefix+`master_configs WHERE id=$1 AND revision=$2`, id, revision).
		Scan(&m.id, &m.revision, &m.endpoint, &m.ip, &m.user, &m.module, &m.secret)
	if err != nil {
		return false, err
	}
	pass, err := objectstore.OpenCredential(key, "master/"+environment+"/"+strconv.FormatInt(m.id, 10), m.secret)
	if err != nil {
		return false, err
	}
	ok := masterOnline(ctx, m, pass)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	state := "fail"
	if ok {
		state = "ok"
	}
	res, err := db.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"master_configs SET state=$3,running=$3 WHERE id=$1 AND revision=$2", m.id, m.revision, state)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return false, sql.ErrNoRows
	}
	return ok, err
}
