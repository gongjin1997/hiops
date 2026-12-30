package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// 工程历史只记录版本参数绑定和规格，通用参数在配置项修订中追溯。
type ParamHistoryItem struct {
	ID          string    `json:"id" label:"历史记录编号"`
	EnvID       string    `json:"envId" label:"环境编号"`
	Category    string    `json:"category" label:"参数类别"`
	Scope       string    `json:"scope" label:"适用范围"`
	ServiceName string    `json:"serviceName,omitempty" label:"服务名称"`
	ParamKey    string    `json:"paramKey" label:"参数名"`
	Action      string    `json:"action" label:"变更动作"`
	OldValue    string    `json:"oldValue,omitempty" label:"变更前"`
	NewValue    string    `json:"newValue,omitempty" label:"变更后"`
	Sensitive   bool      `json:"sensitive" label:"是否敏感"`
	Description string    `json:"description,omitempty" label:"说明"`
	ActorID     string    `json:"actorId,omitempty" label:"操作人编号"`
	ActorName   string    `json:"actorName,omitempty" label:"操作人"`
	CreatedAt   time.Time `json:"createdAt" label:"变更时间"`
}

type ParamHistoryPage struct {
	Items      []ParamHistoryItem `json:"items" required:"true"`
	NextCursor string             `json:"nextCursor,omitempty" label:"下一页游标"`
}

func (item *ParamHistoryItem) redact() {
	if !item.Sensitive {
		return
	}
	if item.OldValue != "" {
		item.OldValue = "已设置"
	}
	if item.NewValue != "" {
		item.NewValue = "已设置"
	}
}

// insertHistoryTx stores one batch in the caller's transaction. It assigns
// IDs and replaces sensitive fields in place before encoding any values.
func insertHistoryTx(ctx context.Context, tx *sql.Tx, items []ParamHistoryItem) error {
	if len(items) == 0 {
		return nil
	}
	for i := range items {
		item := &items[i]
		if item.ID == "" {
			item.ID = store.UID()
		}
		item.redact()
	}
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO delivery_param_history(
 id,environment_id,category,scope,service_name,param_key,action,old_value,new_value,sensitive,description,actor_id,actor_name,created_at)
 SELECT id,"envId",category,scope,coalesce("serviceName",''),"paramKey",action,coalesce("oldValue",''),
 coalesce("newValue",''),sensitive,coalesce(description,''),coalesce("actorId",''),coalesce("actorName",''),clock_timestamp()
 FROM jsonb_to_recordset($1::jsonb) AS p(id text,"envId" text,category text,scope text,"serviceName" text,"paramKey" text,
 action text,"oldValue" text,"newValue" text,sensitive boolean,description text,"actorId" text,"actorName" text)`, string(data))
	return store.RequireRows(result, err, len(items))
}

func (s *Service) handleListHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	project := r.PathValue("environment")
	pg, ok := httpx.ReadCursorParams(w, r, "before", 50, 200, "q", "category", "key", "serviceName")
	if !ok {
		return
	}
	category, key, svc := strings.TrimSpace(pg.Values.Get("category")), strings.TrimSpace(pg.Values.Get("key")), strings.TrimSpace(pg.Values.Get("serviceName"))
	type histCursor struct {
		At    time.Time `json:"at"`
		ID    string    `json:"id"`
		Scope [5]string `json:"scope"`
	}
	scope := [5]string{project, category, key, svc, pg.Query}
	args := []any{project, category, key, svc, pg.Query, pg.Limit + 1}
	before := ""
	if pg.Cursor != "" {
		var cur histCursor
		if httpx.DecodeCursor(pg.Cursor, &cur) != nil || cur.At.IsZero() || cur.ID == "" || strings.ContainsRune(cur.ID, 0) || cur.Scope != scope || httpx.EncodeCursor(cur) != pg.Cursor {
			httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "参数历史翻页游标无效，请重新查询", map[string]any{"field": "before"})
			return
		}
		args = append(args, cur.At, cur.ID)
		before = " AND (created_at,id)<($7,$8)"
	}
	items, err := store.Rows(r.Context(), s.DB, func(row *sql.Rows, it *ParamHistoryItem) error {
		if err := row.Scan(&it.ID, &it.EnvID, &it.Category, &it.Scope, &it.ServiceName, &it.ParamKey, &it.Action,
			&it.OldValue, &it.NewValue, &it.Sensitive, &it.Description, &it.ActorID, &it.ActorName, &it.CreatedAt); err != nil {
			return err
		}
		it.redact()
		return nil
	}, `SELECT id,environment_id,category,scope,service_name,param_key,action,
 old_value,new_value,sensitive,description,actor_id,actor_name,created_at
 FROM delivery_param_history WHERE environment_id=$1 AND ($2='' OR category=$2)
 AND ($3='' OR param_key=$3) AND ($4='' OR service_name=$4)
 AND ($5='' OR strpos(lower(param_key),lower($5))>0 OR strpos(lower(service_name),lower($5))>0
 OR strpos(lower(actor_name),lower($5))>0)`+before+` ORDER BY created_at DESC,id DESC LIMIT $6`, args...)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	next := ""
	if len(items) > pg.Limit {
		items = items[:pg.Limit]
		last := items[len(items)-1]
		next = httpx.EncodeCursor(histCursor{At: last.CreatedAt, ID: last.ID, Scope: scope})
	}
	httpx.WriteJSON(w, http.StatusOK, ParamHistoryPage{Items: items, NextCursor: next})
}
