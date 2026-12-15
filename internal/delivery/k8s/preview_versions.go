package k8s

import (
	"context"
	"database/sql"
	"time"
)

const previewVersionsPath = previewRoot + "/versions"

type ManifestPreviewVersion struct {
	ID      string `json:"id" required:"true" label:"产品版本编号"`
	Product string `json:"product" required:"true" label:"产品编码"`
	Version string `json:"version" required:"true" label:"版本号"`
	Name    string `json:"name" required:"true" label:"名称"`
	Scope   string `json:"scope" required:"true" label:"版本范围" enum:"platform,env_local"`
	EnvID   string `json:"envId" required:"true" label:"所属环境，平台版本为空"`
}

type ManifestPreviewVersions struct {
	Items      []ManifestPreviewVersion `json:"items" required:"true" label:"清单预览可选版本"`
	NextCursor string                   `json:"nextCursor,omitempty" label:"下一页游标"`
}

// The environment, exact service and deploy mode are the same as in
// previewInputs. The source product is derived from the saved revision only.
const selectableVersions = containerCatalog + ` AND ` + previewVersionScope + `
 AND ($3='' OR v.product=$3)
 AND v.id NOT IN ('','.','..') AND v.id=btrim(v.id) AND v.id !~ '[[:cntrl:]/]'
 AND v.version<>'' AND v.version=btrim(v.version) AND v.version !~ '[[:cntrl:]]'`

const previewVersionsSQL = `SELECT v.id,v.product,v.version,v.name,v.scope,v.env_id,v.created_at ` + selectableVersions + `
 AND ($4='' OR strpos(lower(v.product),lower($4))>0 OR strpos(lower(v.version),lower($4))>0 OR strpos(lower(v.name),lower($4))>0)
 AND ($5::timestamptz IS NULL OR (v.created_at,v.id COLLATE "C")<($5,$6::text COLLATE "C"))
 ORDER BY v.created_at DESC,v.id COLLATE "C" DESC LIMIT $7`

func previewVersions(ctx context.Context, tx *sql.Tx, q previewQuery) (any, error) {
	rows, err := tx.QueryContext(ctx, previewVersionsSQL, q.env, q.service, q.product, q.search, q.before, q.afterID, q.limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := ManifestPreviewVersions{Items: make([]ManifestPreviewVersion, 0, q.limit)}
	var at time.Time
	for rows.Next() {
		if len(page.Items) == q.limit {
			page.NextCursor = q.cursor(at, page.Items[q.limit-1].ID)
			break
		}
		var v ManifestPreviewVersion
		if err := rows.Scan(&v.ID, &v.Product, &v.Version, &v.Name, &v.Scope, &v.EnvID, &at); err != nil {
			return nil, err
		}
		page.Items = append(page.Items, v)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return page, rows.Err()
}
