package dbconn

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/lib/pq"

	"hiops/internal/store"
)

// Registration identifies one accepted registration without disclosing settings.
type Registration struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}
type Revisions map[string]Registration

func Catalog(ctx context.Context, q store.Queryer, env string) (Revisions, error) {
	return revisions(ctx, q, env, nil, false)
}

// Selected reads only the referenced connections. Writers take shared locks
// in the same order before committing a checked plan or admitting an execution.
func Selected(ctx context.Context, tx *sql.Tx, env string, names []string, lock bool) (Revisions, error) {
	if len(names) == 0 {
		return nil, nil
	}
	return revisions(ctx, tx, env, names, lock)
}

func revisions(ctx context.Context, q store.Queryer, env string, names []string, lock bool) (Revisions, error) {
	query := `SELECT name,id,revision FROM env_database_connections WHERE environment_id=$1`
	args := []any{env}
	if names != nil {
		query += " AND name=ANY($2::text[])"
		args = append(args, pq.Array(names))
	}
	if lock {
		query += " ORDER BY id FOR SHARE"
	}
	refs := make(Revisions, len(names))
	err := store.EachRow(ctx, q, func(row *sql.Rows) error {
		var name string
		var c Registration
		if err := row.Scan(&name, &c.ID, &c.Revision); err != nil {
			return err
		}
		refs[name] = c
		return nil
	}, query, args...)
	return refs, err
}

func (r Revisions) Lock(ctx context.Context, tx *sql.Tx, env string, names []string) (bool, error) {
	if names == nil {
		names = slices.Collect(maps.Keys(r))
	}
	current, err := Selected(ctx, tx, env, names, true)
	return maps.Equal(r, current), err
}

func (r Revisions) Encode() json.RawMessage {
	if len(r) == 0 {
		return nil
	}
	b, _ := json.Marshal(r)
	return b
}

// Matches compares only the targets being retried. A completed step's
// unrelated connection must not force the remaining work into a new run.
func (r Revisions) Matches(raw json.RawMessage) bool {
	if len(r) == 0 {
		return true
	}
	var approved Revisions
	if json.Unmarshal(raw, &approved) != nil {
		return false
	}
	for name, c := range r {
		if c.ID == "" || approved[name] != c {
			return false
		}
	}
	return true
}

// LookupForRun reads the credential and verifies the accepted revision in a
// single query. The environment, run and name must all refer to the same row.
func LookupForRun(ctx context.Context, db Querier, key, env, run, name string) (Connection, error) {
	if env == "" || run == "" || !ValidName(name) {
		return Connection{}, ErrUnavailable
	}
	row := db.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM env_database_connections c
 WHERE environment_id=$1 AND name=$2 AND EXISTS (
 SELECT 1 FROM exec_runs r WHERE r.id=$3 AND r.environment_id=c.environment_id
 AND r.database_revisions->c.name=jsonb_build_object('id',c.id,'revision',c.revision))`, env, name, run)
	return scanConnection(row, key, env)
}
