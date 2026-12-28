package filestore

import (
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/audit"
	"hiops/internal/httpx"
)

type CollectionBindingInput struct {
	Revision      *int64  `json:"revision" label:"选用配置修订号" required:"true"`
	StoreID       *string `json:"storeId" label:"对象存储编号" required:"true"`
	StoreRevision *int64  `json:"storeRevision" label:"对象存储修订号" required:"true"`
}

type CollectionBinding struct {
	Function string             `json:"function" required:"true"`
	Revision int64              `json:"revision" required:"true"`
	StoreID  string             `json:"storeId" required:"true"`
	Stores   []FileStoreSummary `json:"stores" required:"true"`
}

func (a API) selection(_ http.ResponseWriter, r *http.Request, tx *sql.Tx, _ httpx.Actor) (any, error) {
	out := CollectionBinding{Function: Function, Stores: []FileStoreSummary{}}
	env, ctx := r.PathValue("environment"), r.Context()
	rows, err := tx.QueryContext(ctx, `SELECT coalesce(b.revision,0),coalesce(b.store_id,''),coalesce(s.id,''),coalesce(s.name,''),coalesce(s.revision,0)
 FROM env_environments e LEFT JOIN env_storage_bindings b ON b.environment_id=e.id AND b.function=$2
 LEFT JOIN env_file_stores s ON s.environment_id=e.id WHERE e.id=$1 ORDER BY s.name,s.id`, env, Function)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item FileStoreSummary
		if err := rows.Scan(&out.Revision, &out.StoreID, &item.ID, &item.Name, &item.Revision); err != nil {
			return nil, err
		}
		if item.ID != "" {
			out.Stores = append(out.Stores, item)
		}
	}
	return out, rows.Err()
}

func (a API) selectStore(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor) (any, error) {
	var in CollectionBindingInput
	if !httpx.DecodeLimit(w, r, &in, 4096) {
		return nil, nil
	}
	if in.Revision == nil || *in.Revision < 0 {
		httpx.FailField(w, "revision", "请提供选用修订，首次为 0")
		return nil, nil
	}
	if in.StoreID == nil || in.StoreRevision == nil || *in.StoreID == "" && *in.StoreRevision != 0 || *in.StoreID != "" && *in.StoreRevision <= 0 {
		httpx.FailField(w, "storeId", "请选择本环境的存储和当前修订，解绑请传空编号与修订 0")
		return nil, nil
	}
	env, ctx := r.PathValue("environment"), r.Context()
	id, rev, version := *in.StoreID, *in.StoreRevision, *in.Revision
	if id != "" {
		s, err := load(ctx, tx, id, "FOR SHARE")
		if err != nil {
			return nil, err
		}
		if s.Env != env {
			return nil, sql.ErrNoRows
		}
		if s.Revision != rev {
			return nil, errConflict
		}
		if _, err = s.remote(a.Key); err != nil {
			return nil, err
		}
	}
	// A conditional update cannot create an absent row at a stale revision.
	var next int64
	var err error
	if version == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO env_storage_bindings(environment_id,function,revision,store_id,store_revision)
 VALUES($1,$2,1,nullif($3,''),nullif($4::bigint,0)) ON CONFLICT DO NOTHING RETURNING revision`, env, Function, id, rev).Scan(&next)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE env_storage_bindings SET revision=revision+1,store_id=nullif($3,''),store_revision=nullif($4::bigint,0)
 WHERE environment_id=$1 AND function=$2 AND revision=$5 RETURNING revision`, env, Function, id, rev, version).Scan(&next)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errConflict
	}
	if err != nil {
		return nil, err
	}
	if err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: env, ActorType: actor.SubjectType, ActorID: actor.ID, ActorName: actor.Username,
		Action: "env.integration.store.select", ResourceType: "integration", ResourceID: Function, Outcome: "success",
		Detail: map[string]any{"revision": next, "storeId": id, "storeRevision": rev}}); err != nil {
		return nil, err
	}
	return a.selection(w, r, tx, actor)
}
