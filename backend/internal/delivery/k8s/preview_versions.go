package k8s

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/store"
)

const previewVersionsPath = previewRoot + "/versions"

type ManifestPreviewVersion struct {
	ID      string `json:"id" required:"true" label:"产品版本编号"`
	Product string `json:"product" required:"true" label:"产品编码"`
	Version string `json:"version" required:"true" label:"版本号"`
	Name    string `json:"name" required:"true" label:"名称"`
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

const previewVersionsSQL = `SELECT v.id,v.product,v.version,v.name,v.created_at ` + selectableVersions + `
 AND ($4='' OR strpos(lower(v.product),lower($4))>0 OR strpos(lower(v.version),lower($4))>0 OR strpos(lower(v.name),lower($4))>0)
 AND ($5::timestamptz IS NULL OR (v.created_at,v.id COLLATE "C")<($5,$6::text COLLATE "C"))
 ORDER BY v.created_at DESC,v.id COLLATE "C" DESC LIMIT $7`

func previewVersions(ctx context.Context, tx *sql.Tx, q previewQuery) (any, error) {
	var at time.Time
	items, next, err := store.CursorPage(ctx, tx, q.limit, func(row *sql.Rows, it *ManifestPreviewVersion) error {
		return row.Scan(&it.ID, &it.Product, &it.Version, &it.Name, &at)
	}, func(last *ManifestPreviewVersion) string { return q.cursor(at, last.ID) }, previewVersionsSQL, q.env, q.service, q.product, q.search, q.before, q.afterID, q.limit+1)
	if err != nil {
		return nil, err
	}
	return ManifestPreviewVersions{Items: items, NextCursor: next}, nil
}
