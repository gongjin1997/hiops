package site

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
	"hiops/internal/store"
)

// PlanRevision 供预检、生成计划和执行前复核共用。预检只读摘要，不读 YAML。
type PlanRevision struct {
	ID, Content, Digest, SourceVersionID string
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

func (s RevisionSelection) Read(ctx context.Context, tx *sql.Tx, env string) (map[string]PlanRevision, error) {
	return s.read(ctx, tx, env, true)
}

func (s RevisionSelection) read(ctx context.Context, q siteQueryer, env string, content bool) (map[string]PlanRevision, error) {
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
		if err := rows.Scan(&name, &rev.ID, &rev.Revision, &rev.Content, &rev.Digest, &rev.SourceVersionID, &rev.Pending); err != nil {
			return err
		}
		rev.Historical = s.Pinned[name] != ""
		out[name] = rev
		return nil
	}, `SELECT sel.name,coalesce(r.id,''),coalesce(r.revision,0),
 CASE WHEN $4 THEN coalesce(r.content,'') ELSE '' END,coalesce(r.content_sha256,''),coalesce(r.source_version_id,''),
 CASE WHEN sel.pin='' THEN (SELECT count(*) FROM delivery_k8s_manifest_revisions
 WHERE environment_id=$1 AND product=$5 AND service_name=sel.name AND status='pending') ELSE 0 END
 FROM (SELECT * FROM unnest($2::text[],$3::text[]) input(name,pin) ORDER BY name) sel
 LEFT JOIN LATERAL (
  SELECT id,revision,content,content_sha256,source_version_id FROM delivery_k8s_manifest_revisions
  WHERE environment_id=$1 AND product=$5 AND service_name=sel.name AND
   ((sel.pin='' AND status='active') OR (id=sel.pin AND status IN ('active','superseded')))`+lock+`
 ) r ON true`, env, pq.Array(s.Services), ids, content, s.Product)
	return out, err
}
