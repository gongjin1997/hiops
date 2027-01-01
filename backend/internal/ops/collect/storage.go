package collect

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"

	"hiops/internal/environment/filestore"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

type location struct {
	filestore.Ref
	Object string
	remote objectstore.Store
}

func (l location) pin(env, job, target string) string {
	raw, _ := json.Marshal([]any{env, job, target, l.ID, l.Revision, l.Object})
	return store.TokenDigest(string(raw))
}

func (b binding) location(ctx context.Context, tx *sql.Tx, key string) (location, error) {
	var l location
	err := tx.QueryRowContext(ctx, `SELECT store_id,store_revision,object_key FROM ops_collection_objects
 WHERE environment_id=$1 AND job=$2 AND target_id=$3 AND archive_pin=$4 AND expires_at>clock_timestamp() FOR SHARE`, b.Env, b.Job, b.Target, b.Pin).Scan(&l.ID, &l.Revision, &l.Object)
	if err != nil || b.Pin == "" || l.pin(b.Env, b.Job, b.Target) != b.Pin {
		return location{}, ErrDenied
	}
	l.remote, err = l.Resolve(ctx, tx, b.Env, key)
	if err != nil {
		return location{}, ErrDenied
	}
	return l, nil
}

func (l location) part(index int64) string {
	return l.Object + "-" + strconv.FormatInt(index, 10)
}
