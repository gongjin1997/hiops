package k8s

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/deploy/step"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const previewSnapshotsPath = previewRoot + "/snapshots"

type ManifestPreviewSnapshot struct {
	ProjectID       string `json:"projectId" required:"true" label:"交付工程编号"`
	Name            string `json:"name" required:"true" label:"工程名称"`
	EnvID           string `json:"envId" required:"true" label:"所属环境"`
	Product         string `json:"product" required:"true" label:"产品编码"`
	ParamSnapshotID string `json:"paramSnapshotId" required:"true" label:"本次服务预览使用的工程参数快照编号"`
}

type ManifestPreviewSnapshots struct {
	Items      []ManifestPreviewSnapshot `json:"items" required:"true" label:"同环境同产品的工程参数快照"`
	NextCursor string                    `json:"nextCursor,omitempty" label:"下一页游标"`
}

func previewSnapshotOperation() openapi.OperationOverride {
	op := previewCatalogOperation("按工程名称或快照编号搜索，忽略大小写，字面匹配")
	op.Description += " 只列工程所指的有效快照关联。当前参数须另选 current。"
	op.QueryParameters = append(op.QueryParameters, map[string]any{"name": "versionId", "in": "query", "required": true, "description": "本次预览选定的产品版本编号", "schema": map[string]any{"type": "string", "minLength": 1}})
	return op
}

// The original POST applies strings.TrimSpace before recognizing current.
// PostgreSQL btrim without a cutset would miss e.g. non-breaking spaces.
// Exclude changed references before pagination, never normalize them.
const previewSpace = " \t\n\v\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"

// 一个服务在一个工程里只有一个标准容器目标。只重试主机或其他服务时，
// 容器继续使用原快照。此处只列当前关联的编号，预览时才解密。
const previewSnapshotsSQL = `SELECT p.id,p.name,p.environment_id,p.product,s.id,p.created_at
 FROM delivery_v2_projects p
 LEFT JOIN delivery_v2_plan_items i ON i.project_id=p.id AND i.environment_id=p.environment_id
    AND i.service_name=$8 AND i.target_key=$9 AND i.target_kind='container'
 JOIN delivery_v2_param_snapshots s ON s.project_id=p.id AND s.id=coalesce(i.param_snapshot_id,p.param_snapshot_id)
 WHERE p.environment_id=$1 AND p.product=$2
 AND p.id<>'' AND p.id=btrim(p.id,$7) AND p.id !~ '[[:cntrl:]]'
 AND lower(s.id) NOT IN ('','.','..','current')
 AND s.id=btrim(s.id,$7) AND s.id !~ '[[:cntrl:]/]'
 AND ($3='' OR strpos(lower(p.name),lower($3))>0 OR strpos(lower(s.id),lower($3))>0)
 AND ($4::timestamptz IS NULL OR (p.created_at,p.id COLLATE "C")<($4,$5::text COLLATE "C"))
 ORDER BY p.created_at DESC,p.id COLLATE "C" DESC LIMIT $6`

func previewSnapshots(ctx context.Context, tx *sql.Tx, q previewQuery) (any, error) {
	// A client-supplied product or a previously issued cursor is never proof
	// that the version is still eligible for this revision and service.
	var product string
	if err := tx.QueryRowContext(ctx, "SELECT v.product "+selectableVersions+" AND v.id=$4", q.env, q.service, q.product, q.version).Scan(&product); err != nil {
		return nil, err
	}
	var at time.Time
	items, next, err := store.CursorPage(ctx, tx, q.limit, func(row *sql.Rows, it *ManifestPreviewSnapshot) error {
		return row.Scan(&it.ProjectID, &it.Name, &it.EnvID, &it.Product, &it.ParamSnapshotID, &at)
	}, func(last *ManifestPreviewSnapshot) string { return q.cursor(at, last.ProjectID) }, previewSnapshotsSQL, q.env, product, q.search, q.before, q.afterID, q.limit+1, previewSpace, q.service, step.ContainerTargetKey(product, q.service))
	if err != nil {
		return nil, err
	}
	return ManifestPreviewSnapshots{Items: items, NextCursor: next}, nil
}
