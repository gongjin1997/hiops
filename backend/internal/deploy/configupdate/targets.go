package configupdate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"hiops/internal/httpx"

	"github.com/lib/pq"
)

// Match the safe candidates contract. Validate optional legacy identifiers
// without accepting a number, array or object that happens to stringify alike.
func identity(column, key, expected string) string {
	prop := column + ".payload->'" + key + "'"
	return "(" + prop + " IS NULL OR " + prop + " IN ('null'::jsonb,'\"\"'::jsonb,to_jsonb(" + expected + "::text)))"
}

func targetFilter() string {
	checks := []string{
		`$1::text<>'' AND $2::text<>'' AND l.payload->'appId'=to_jsonb($1::text)`,
		`btrim(l.id)<>'' AND btrim(p.id)<>'' AND jsonb_typeof(p.payload->'confId')='string'`,
		`coalesce(jsonb_typeof(l.payload->'labelName'),'null') IN ('string','null')`,
		`coalesce(jsonb_typeof(l.payload->'name'),'null') IN ('string','null')`,
		`coalesce(nullif(btrim(l.payload->>'labelName'),''),btrim(l.payload->>'name'),'')<>''`,
		`NOT (p.payload ?| ARRAY['secretValue','secretEncB64'])`,
		`(NOT (p.payload ? 'sensitive') OR p.payload->'sensitive'='false'::jsonb)`,
		`jsonb_typeof(p.payload->'key')='string' AND btrim(p.payload->>'key')<>''`,
		`jsonb_typeof(p.payload->'name')='string' AND btrim(p.payload->>'name')<>''`,
		`jsonb_typeof(p.payload->'type')='string' AND lower(btrim(p.payload->>'type')) IN ('string','json','hosts')`,
		identity("l", "confId", "l.id"), identity("p", "appId", "$1"),
		identity("p", "labelId", "l.id"), identity("p", "paramsId", "p.id"),
	}
	for _, alias := range []string{"p", "l"} {
		checks = append(checks, identity(alias, "id", alias+".id"))
		for _, key := range []string{"envId", "environmentId", "projectId"} {
			checks = append(checks, identity(alias, key, "$2"))
		}
	}
	return " FROM config_items p JOIN config_labels l ON l.id=p.payload->>'confId' WHERE " + strings.Join(checks, " AND ")
}

var eligible = targetFilter()

var (
	ErrUnavailable = errors.New("配置项已失效或不允许更新")
	ErrConflict    = errors.New("配置项或所属标签已变化，请重新核对后建栈")
	ErrPermission  = errors.New("原执行人的部署或配置写入权限已失效")
)

type reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func Available(ctx context.Context, db *sql.DB, env, app string) (bool, error) {
	var ok bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+eligible+")", app, env).Scan(&ok)
	return ok, err
}

// Freeze the latest history number and row generations. xmin/sequence also
// detect legacy edits and delete/recreate cycles that do not append history.
func inspect(ctx context.Context, q reader, b Binding, rows []Row, lock bool) (map[string]Row, error) {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.PID
	}
	stmt := `SELECT p.id,l.id,btrim(p.payload->>'key'),btrim(p.payload->>'name'),lower(btrim(p.payload->>'type')),
 p.sequence::text||':'||p.xmin::text,l.sequence::text||':'||l.xmin::text,
 (SELECT coalesce(max(revision),0) FROM config_item_histories h WHERE h.environment_id=$2 AND h.conf_id=p.id)` +
		eligible + ` AND p.id=ANY($3) ORDER BY p.id COLLATE "C"`
	if lock {
		stmt += " FOR UPDATE OF p NOWAIT FOR SHARE OF l NOWAIT"
	}
	rs, err := q.QueryContext(ctx, stmt, b.App, b.Env, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	result := make(map[string]Row, len(rows))
	for rs.Next() {
		var row Row
		if err := rs.Scan(&row.PID, &row.ConfID, &row.Key, &row.Name, &row.Type, &row.Version, &row.LabelVersion, &row.Revision); err != nil {
			return nil, err
		}
		result[row.PID] = row
	}
	return result, rs.Err()
}

func mismatch(in, current Row) string {
	switch {
	case current.PID == "":
		return "pid"
	case in.ConfID != current.ConfID:
		return "confId"
	case in.Key != current.Key:
		return "key"
	case in.Type != current.Type:
		return "type"
	case in.Name != current.Name:
		return "name"
	case in.Revision >= 0 && in.Revision != current.Revision || in.Version != "" && in.Version != current.Version || in.LabelVersion != "" && in.LabelVersion != current.LabelVersion:
		return "revision"
	}
	return ""
}

func Check(ctx context.Context, db *sql.DB, b Binding, rows []Row, path string, fields *httpx.FieldErrors) error {
	if len(rows) == 0 {
		return nil
	}
	current, err := inspect(ctx, db, b, rows, false)
	if err != nil {
		return err
	}
	for i, row := range rows {
		target := current[row.PID]
		if key := mismatch(row, target); key != "" {
			message := ErrUnavailable.Error()
			if key == "revision" {
				message = ErrConflict.Error()
			}
			fields.Add(fmt.Sprintf("%s[%d].%s", path, i, key), message)
			continue
		}
		rows[i].Revision, rows[i].Version, rows[i].LabelVersion = target.Revision, target.Version, target.LabelVersion
	}
	return nil
}
