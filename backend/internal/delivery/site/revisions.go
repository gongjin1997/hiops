package site

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
	"hiops/internal/delivery/version"
	"hiops/internal/store"
)

// PlanRevision 供预检、生成计划和执行前复核共用。预检只读摘要，不读 YAML。
type PlanRevision struct {
	ID, Content, Digest, SourceVersionID string
	fileID, fileScope                    string
	Revision, Pending                    int
	Historical                           bool
}

type RevisionSelection struct {
	Product  string
	Services []string
	// Pinned 只来自相同实例的成功交付回执或已保存的回滚计划。
	Pinned   map[string]string
	ForShare bool
}

func (s RevisionSelection) Read(ctx context.Context, tx *sql.Tx, env, key string) (map[string]PlanRevision, error) {
	out, err := s.metadata(ctx, tx, env)
	if err != nil {
		return nil, err
	}
	for name, rev := range out {
		if rev.ID == "" {
			continue
		}
		rev.Content, err = version.ManifestText(ctx, tx, key, rev.fileScope, rev.fileID, rev.Digest)
		if err != nil {
			return nil, err
		}
		out[name] = rev
	}
	return out, nil
}

func (s RevisionSelection) metadata(ctx context.Context, q siteQueryer, env string) (map[string]PlanRevision, error) {
	ids := make(pq.StringArray, len(s.Services))
	for i, name := range s.Services {
		ids[i] = s.Pinned[name]
	}
	lock := ""
	if s.ForShare {
		lock = " FOR SHARE"
	}
	out := make(map[string]PlanRevision, len(ids))
	err := store.EachRow(ctx, q, func(rows *sql.Rows) error {
		var name string
		var rev PlanRevision
		if err := rows.Scan(&name, &rev.ID, &rev.Revision, &rev.fileID, &rev.fileScope, &rev.Digest, &rev.SourceVersionID, &rev.Pending); err != nil {
			return err
		}
		rev.Historical = s.Pinned[name] != ""
		out[name] = rev
		return nil
	}, `SELECT sel.name,coalesce(r.id,''),coalesce(r.revision,0),
 coalesce(r.file_id,''),coalesce(r.file_scope,''),coalesce(f.sha256,''),coalesce(r.source_version_id,''),
 CASE WHEN sel.pin='' THEN (SELECT count(*) FROM delivery_k8s_manifest_revisions
 WHERE environment_id=$1 AND product=$4 AND service_name=sel.name AND status='pending') ELSE 0 END
 FROM (SELECT * FROM unnest($2::text[],$3::text[]) input(name,pin) ORDER BY name) sel
 LEFT JOIN LATERAL (
  SELECT id,revision,file_id,file_scope,source_version_id FROM delivery_k8s_manifest_revisions
  WHERE environment_id=$1 AND product=$4 AND service_name=sel.name AND
   ((sel.pin='' AND status='active') OR (id=sel.pin AND status IN ('active','superseded')))`+lock+`
 ) r ON true LEFT JOIN artifact_files f ON f.id=r.file_id`, env, pq.Array(s.Services), ids, s.Product)
	return out, err
}
