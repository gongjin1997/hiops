package release

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

type releaseCursor struct {
	Time time.Time `json:"t"`
	ID   string    `json:"id"`
}

func encodeReleaseCursor(r ReleaseListItem) string {
	b, _ := json.Marshal(releaseCursor{r.CreatedAt, r.ID})
	return base64.RawURLEncoding.EncodeToString(b)
}
func parseReleaseCursor(s string) (releaseCursor, error) {
	var c releaseCursor
	b, e := base64.RawURLEncoding.DecodeString(s)
	if e != nil || len(b) > 400 || json.Unmarshal(b, &c) != nil || c.Time.IsZero() || !ValidReleaseText(c.ID, 128) {
		return c, httpx.ChangeBad("发布分页游标无效")
	}
	return c, nil
}

type ReleasePage struct {
	Items []ReleaseListItem `json:"items" present:"true"`
	Next  string            `json:"next"`
}

func loadReleasePage(ctx context.Context, db *sql.DB, p string, limit int, before releaseCursor, status, term, application string) (ReleasePage, error) {
	var at any
	if !before.Time.IsZero() {
		at = before.Time
	}
	items, err := store.Rows(ctx, db, func(row *sql.Rows, v *ReleaseListItem) error {
		return row.Scan(&v.ID, &v.ProjectID, &v.Name, &v.Application, &v.ArtifactName, &v.ArtifactVersion, &v.ConfigVersionID, &v.Status, &v.Operation, &v.CreatedAt, &v.NodeCount)
	}, `SELECT id,environment_id,name,application,artifact_name,artifact_version,config_version_id,status,operation,created_at,
 (SELECT count(*) FROM release_tasks t WHERE t.release_id=r.id)
 FROM release_records r WHERE environment_id=$1 AND ($2='' OR status=$2)
 AND ($3='' OR strpos(lower(name||' '||application||' '||artifact_name),lower($3))>0)
 AND ($4::timestamptz IS NULL OR (created_at,id)<($4::timestamptz,$5::text))
 AND ($6='' OR application=$6)
 ORDER BY created_at DESC,id DESC LIMIT $7`, p, status, term, at, before.ID, application, limit+1)
	if err != nil {
		return ReleasePage{}, err
	}
	page := ReleasePage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		page.Next = encodeReleaseCursor(items[limit-1])
	}
	return page, nil
}
