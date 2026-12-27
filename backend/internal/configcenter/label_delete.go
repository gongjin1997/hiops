package configcenter

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/httpx"

	"github.com/lib/pq"
)

// Use the same scope as the label index. A stale client may still point at
// a label that was removed after it opened the editor.
func requireLabel(ctx context.Context, tx *sql.Tx, app, env, id string) error {
	var label string
	return tx.QueryRowContext(ctx, `SELECT l.id FROM config_labels l WHERE l.id=$3 AND `+configLabelScope+` FOR SHARE`, app, env, id).Scan(&label)
}

func (a V1API) handleDeleteLabel(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	ctx := r.Context()
	env, id := r.PathValue("project"), strings.TrimSpace(r.PathValue("id"))
	db, app, err := a.OpenEnvDB(ctx, env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	tx, err := beginConfigWrite(ctx, db, nil, true)
	if err != nil {
		itemWriteError(w, err)
		return
	}
	defer tx.Rollback()
	if err = requireLabel(ctx, tx, app, env, id); errors.Is(err, sql.ErrNoRows) || id == "default" {
		httpx.Fail(w, http.StatusNotFound, "配置标签不存在")
		return
	} else if err != nil {
		httpx.InternalError(w, err)
		return
	}

	// Keys are not globally unique. Moving a label must not make an existing
	// default key ambiguous for paste or for lookups by key.
	var collision bool
	err = tx.QueryRowContext(ctx, `WITH scoped AS (
 SELECT `+configBucket+` AS bucket, i.payload->>'key' AS key
 FROM config_items i WHERE `+configItemScope+`
 )
 SELECT EXISTS (SELECT FROM scoped src JOIN scoped dst USING(key)
 WHERE src.bucket=$3 AND dst.bucket='default')`, app, env, id).Scan(&collision)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if collision {
		httpx.Fail(w, http.StatusConflict, "默认标签已有同名配置项，请先处理重名的键再删除标签")
		return
	}
	moved, err := moveConfigItems(ctx, tx, app, env, id, actor.ID)
	if err != nil {
		itemWriteError(w, err)
		return
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM config_labels WHERE id=$1", id); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		itemWriteError(w, err)
		return
	}
	a.recordAudit(ctx, env, actor, "config.label.delete", id, map[string]any{"moved": moved})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// Move the original rows in place. Only the grouping and edit metadata
// change. The new revision uses the same redacted body as a manual save.
func moveConfigItems(ctx context.Context, tx *sql.Tx, app, env, label, actor string) (int, error) {
	rows, err := tx.QueryContext(ctx, `UPDATE config_items i SET payload=i.payload || jsonb_build_object(
 'labelId','default','confId','default','appId',$1::text,'updatedBy',$4::text,'updatedAt',$5::text)
 WHERE `+configItemScope+` AND `+configBucket+`=$3
 RETURNING i.id,i.payload`, app, env, label, actor, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var ids, bodies []string
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return 0, err
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return 0, err
		}
		item := sanitizeConfigItem(id, doc)
		ids = append(ids, id)
		bodies = append(bodies, item.historyBody())
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	// One insert for all moved items. The UPDATE holds their row locks, so
	// revision numbering follows the same rule as handleUpsertItem.
	_, err = tx.ExecContext(ctx, `INSERT INTO config_item_histories(project_id,conf_id,environment,tag,revision,body,actor)
 SELECT $1, m.id,$1,'default',
 coalesce((SELECT max(h.revision) FROM config_item_histories h WHERE h.project_id=$1 AND h.conf_id=m.id),0)+1,
 m.body::jsonb,$2 FROM unnest($3::text[],$4::text[]) m(id,body)`, env, actor, pq.Array(ids), pq.Array(bodies))
	return len(ids), err
}

func (item ConfigItemWriteResponse) historyBody() string {
	value := item.Value
	if item.Sensitive {
		value = "未设置"
		if item.HasValue {
			value = "已设置"
		}
	}
	raw, _ := json.Marshal(map[string]any{
		"key": item.Key, "name": item.Name, "type": item.Type, "sensitive": item.Sensitive,
		"description": item.Description, "value": value,
	})
	return string(raw)
}
