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
	Product     string    `json:"product" label:"产品标识" required:"true"`
	Category    string    `json:"category" label:"参数类别"`
	Scope       string    `json:"scope" label:"适用范围"`
	ServiceName string    `json:"serviceName,omitempty" label:"服务名称"`
	ParamKey    string    `json:"paramKey" label:"参数名"`
	Action      string    `json:"action" label:"变更动作"`
	OldValue    string    `json:"oldValue,omitempty" label:"变更前"`
	NewValue    string    `json:"newValue,omitempty" label:"变更后"`
	Sensitive   bool      `json:"sensitive" label:"是否敏感"`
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

// 整批绑定和规格共用环境、产品和操作人。敏感值先脱敏再序列化。
func (w *planWrite) insertHistoryTx(ctx context.Context, tx *sql.Tx, actorName string) error {
	if len(w.history) == 0 {
		return nil
	}
	for i := range w.history {
		item := &w.history[i]
		item.ID = store.UID()
		item.redact()
	}
	data, err := json.Marshal(w.history)
	if err != nil {
		return err
	}
	if actorName = strings.TrimSpace(actorName); actorName == "" {
		actorName = w.actorID
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO delivery_param_history(
 id,environment_id,product,category,scope,service_name,param_key,action,old_value,new_value,sensitive,actor_id,actor_name,created_at)
 SELECT id,$2,$3,category,scope,coalesce("serviceName",''),"paramKey",action,coalesce("oldValue",''),
 coalesce("newValue",''),sensitive,$4,$5,clock_timestamp()
 FROM jsonb_to_recordset($1::jsonb) AS p(id text,category text,scope text,"serviceName" text,"paramKey" text,
 action text,"oldValue" text,"newValue" text,sensitive boolean)`, string(data), w.envID, w.product, w.actorID, actorName)
	return store.RequireRows(result, err, len(w.history))
}

func (s *Service) handleListHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	env := r.PathValue("environment")
	pg, ok := httpx.ReadCursorParams(w, r, "before", 50, 200, "q", "product", "category", "key", "serviceName")
	if !ok {
		return
	}
	field := func(key string) string { return strings.TrimSpace(pg.Values.Get(key)) }
	product, category, key, svc := field("product"), field("category"), field("key"), field("serviceName")
	type histCursor struct {
		At    time.Time `json:"at"`
		ID    string    `json:"id"`
		Scope [6]string `json:"scope"`
	}
	scope := [6]string{env, product, category, key, svc, pg.Query}
	var cur histCursor
	if pg.Cursor != "" {
		if httpx.DecodeCursor(pg.Cursor, &cur) != nil || cur.At.IsZero() || cur.ID == "" || strings.ContainsRune(cur.ID, 0) || cur.Scope != scope || httpx.EncodeCursor(cur) != pg.Cursor {
			httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "参数历史翻页游标无效，请重新查询", map[string]any{"field": "before"})
			return
		}
	}
	items, next, err := store.CursorPage(r.Context(), s.DB, pg.Limit, func(row *sql.Rows, it *ParamHistoryItem) error {
		err := row.Scan(&it.ID, &it.EnvID, &it.Product, &it.Category, &it.Scope, &it.ServiceName, &it.ParamKey, &it.Action,
			&it.OldValue, &it.NewValue, &it.Sensitive, &it.ActorID, &it.ActorName, &it.CreatedAt)
		it.redact()
		return err
	}, func(last *ParamHistoryItem) string {
		return httpx.EncodeCursor(histCursor{At: last.CreatedAt, ID: last.ID, Scope: scope})
	}, `SELECT id,environment_id,product,category,scope,service_name,param_key,action,
 old_value,new_value,sensitive,actor_id,actor_name,created_at
 FROM delivery_param_history WHERE environment_id=$1 AND ($2='' OR product=$2) AND ($3='' OR category=$3)
 AND ($4='' OR param_key=$4) AND ($5='' OR service_name=$5)
 AND ($6='' OR strpos(lower(product),lower($6))>0 OR strpos(lower(param_key),lower($6))>0
  OR strpos(lower(service_name),lower($6))>0 OR strpos(lower(actor_name),lower($6))>0)
 AND ($7='' OR (created_at,id)<($8,$7))
 ORDER BY created_at DESC,id DESC LIMIT $9`, env, product, category, key, svc, pg.Query, cur.ID, cur.At, pg.Limit+1)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ParamHistoryPage{Items: items, NextCursor: next})
}
