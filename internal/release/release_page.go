package release

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"time"

	"hiops/internal/httpx"
)

type releaseCursor struct {
	Time time.Time `json:"t"`
	ID   string    `json:"id"`
}

func encodeReleaseCursor(r ReleaseRecord) string {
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

type releasePage struct {
	Items []ReleaseRecord `json:"items"`
	Next  string          `json:"next"`
}

func loadReleasePage(ctx context.Context, tx *sql.Tx, p string, limit int, before releaseCursor, status, term, application, environment string) (releasePage, error) {
	page := releasePage{Items: []ReleaseRecord{}}
	var at any
	if !before.Time.IsZero() {
		at = before.Time
	}
	rows, e := tx.QueryContext(ctx, `SELECT `+releaseColumns+` FROM release_records WHERE project_id=$1 AND ($2='' OR status=$2)
 AND ($3='' OR strpos(lower(name||' '||application||' '||artifact_name||' '||environment),lower($3))>0)
 AND ($4::timestamptz IS NULL OR (created_at,id)<($4::timestamptz,$5::text))
 AND ($6='' OR application=$6) AND ($7='' OR environment=$7)
 ORDER BY created_at DESC,id DESC LIMIT $8`, p, status, term, at, before.ID, application, environment, limit+1)
	if e != nil {
		return page, e
	}
	defer rows.Close()
	for rows.Next() {
		v, e := readRelease(rows)
		if e != nil {
			return page, e
		}
		page.Items = append(page.Items, v)
	}
	if e = rows.Err(); e != nil {
		return page, e
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.Next = encodeReleaseCursor(page.Items[limit-1])
	}
	if e = loadReleaseNodes(ctx, tx, page.Items); e != nil {
		return page, e
	}
	return page, nil
}
