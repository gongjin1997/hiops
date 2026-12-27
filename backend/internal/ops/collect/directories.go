package collect

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/agentproto"
	"hiops/internal/store"
)

var ErrDirectory = errors.New("本环境没有该目录授权")
var ErrDirectoryRevision = errors.New("目录授权已变化，请刷新后重新选择")
var ErrOptions = errors.New("节点不支持授权目录或末尾片段，请先升级节点")

func SupportsOptions(r *http.Request) bool {
	v := r.Header.Values(agentproto.CollectionScopeHeader)
	return len(v) == 1 && v[0] == agentproto.CollectionScopeVersion && WantsStream(r)
}

func (p Plan) directory(ctx context.Context, tx *sql.Tx, env string, lock bool) (string, error) {
	if !agentproto.ValidCollectionSelection(p.Path, p.Collection, false) {
		return "", ErrDenied
	}
	if p.Collection == nil || p.Collection.DirectoryID == "" {
		return "", nil
	}
	query := `SELECT root_path,revision FROM ops_collection_directories WHERE environment_id=$1 AND id=$2 AND revoked_at IS NULL`
	if lock {
		query += " FOR SHARE"
	}
	var root string
	var revision int64
	err := tx.QueryRowContext(ctx, query, env, p.Collection.DirectoryID).Scan(&root, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrDirectory
	}
	if err != nil {
		return "", err
	}
	if revision != p.Collection.Revision {
		return "", ErrDirectoryRevision
	}
	if !agentproto.ValidCollectionDirectory(root) {
		return "", ErrDenied
	}
	return root, nil
}

func (p Plan) resolved(ctx context.Context, tx *sql.Tx, env string, lock bool) (*agentproto.CollectionOptions, error) {
	root, err := p.directory(ctx, tx, env, lock)
	if err != nil {
		return nil, ErrDenied
	}
	if root != "" && store.TokenDigest(root) != p.DirectoryHash {
		return nil, ErrDenied
	}
	if p.Collection == nil {
		return nil, nil
	}
	opts := *p.Collection
	opts.Root = root
	return &opts, nil
}

// ClaimOptions returns the physical root only to the authenticated node and
// only after checking the request as it exists at the moment of dispatch.
func ClaimOptions(r *http.Request, tx *sql.Tx, env, app, target string) (*agentproto.CollectionOptions, error) {
	b, err := lookup(r.Context(), tx, env, target)
	if err != nil {
		return nil, err
	}
	if err = b.checkAgent(r, tx, app, "queued"); err != nil {
		return nil, err
	}
	return b.Plan.resolved(r.Context(), tx, env, true)
}
