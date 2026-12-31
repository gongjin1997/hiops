package site

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

func (s *Service) handleInventoryChanges(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	pg, ok := httpx.ReadPageParams(w, r, 20, "serviceName", "targetKey", "state")
	if !ok {
		return
	}
	service, target, state := pg.Values.Get("serviceName"), pg.Values.Get("targetKey"), pg.Values.Get("state")
	if strings.TrimSpace(service) == "" || strings.TrimSpace(target) == "" || state != "" && state != "pending" && state != "reviewed" {
		httpx.Fail(w, http.StatusBadRequest, "请选择服务、实例和有效的核对状态")
		return
	}
	page, err := s.ListInventoryChanges(r.Context(), r.PathValue("environment"), service, target, state == "reviewed", pg)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

// 同机共享的记录只记一次。与具体服务关联的记录不能跨实例读取或确认。
const inventoryChangeScope = ` FROM delivery_live_inventory_events
 WHERE environment_id=$1 AND target_key=$2 AND service_name IN ('',$3)
 AND EXISTS(SELECT FROM delivery_live_inventory WHERE environment_id=$1 AND target_key=$2 AND service_name=$3)`

func (s *Service) ListInventoryChanges(ctx context.Context, env, service, target string, reviewed bool, pg httpx.PageParams) (InventoryEventPage, error) {
	page := InventoryEventPage{Page: pg.Page, PageSize: pg.PageSize}
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		const filter = inventoryChangeScope + ` AND (acknowledged_at IS NOT NULL)=$4`
		if err := tx.QueryRowContext(ctx, "SELECT count(*)"+filter, env, target, service, reviewed).Scan(&page.Total); err != nil {
			return err
		}
		var err error
		var runs []string
		page.Items, err = store.Rows(ctx, tx, func(rows *sql.Rows, e *InventoryExternalEvent) error {
			if err := rows.Scan(&e.ID, &e.ServiceName, &e.SourceKind, &e.RunID, &e.StackID, &e.Summary, &e.Actor, &e.At, &e.AcknowledgedBy, &e.AcknowledgedAt); err != nil {
				return err
			}
			if e.SourceKind == "deploy_stack" && e.RunID != "" {
				runs = append(runs, e.RunID)
			}
			return nil
		}, `SELECT id,service_name,source_kind,run_id,stack_id,summary,`+store.PersonName("actor")+`,at,`+store.PersonName("acknowledged_by")+`,acknowledged_at`+filter+` ORDER BY at DESC,id DESC LIMIT $5 OFFSET $6`, env, target, service, reviewed, pg.PageSize, pg.Offset())
		if err != nil || len(runs) == 0 {
			return err
		}
		// 堆栈由执行编号反查，避免为每个目标、每一步重复存储映射。
		return store.InEnvironment(ctx, tx, env, func() error {
			ids := make(map[string]string, len(runs))
			if err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
				var run, id string
				if err := rows.Scan(&run, &id); err != nil {
					return err
				}
				ids[run] = id
				return nil
			}, `SELECT execution_run_id,id FROM deploy_stacks WHERE execution_run_id=ANY($1::text[])`, pq.Array(runs)); err != nil {
				return err
			}
			for i := range page.Items {
				if page.Items[i].SourceKind == "deploy_stack" {
					page.Items[i].StackID = ids[page.Items[i].RunID]
				}
			}
			return nil
		})
	})
	if err != nil {
		return InventoryEventPage{}, err
	}
	return page, nil
}

func (s *Service) handleAcknowledgeExternalEvents(w http.ResponseWriter, r *http.Request, actor httpx.Actor, req AcknowledgeExternalEventsRequest) {
	actor.SubjectType = actorSubj(r)
	n, err := s.AcknowledgeExternalEvents(r.Context(), r.PathValue("environment"), actor, req)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"acknowledged": n})
}

// 只确认请求中列出的变更。查看之后到达的回执、其他服务或其他页都保持原状态。
func (s *Service) AcknowledgeExternalEvents(ctx context.Context, env string, actor httpx.Actor, req AcknowledgeExternalEventsRequest) (int, error) {
	if strings.TrimSpace(req.TargetKey) == "" {
		return 0, httpx.ReleaseField("targetKey", "请选择主机或工作负载")
	}
	if strings.TrimSpace(req.ServiceName) == "" {
		return 0, httpx.ReleaseField("serviceName", "请选择服务")
	}
	if len(req.EventIDs) == 0 || len(req.EventIDs) > httpx.MaxPageSize {
		return 0, httpx.ReleaseField("eventIds", "请提交本页已核对的变更")
	}
	seen := make(map[string]bool, len(req.EventIDs))
	for _, id := range req.EventIDs {
		if !httpx.ValidText(id, 128) || seen[id] {
			return 0, httpx.ReleaseField("eventIds", "变更编号无效或重复")
		}
		seen[id] = true
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := httpx.AuthorizeChange(ctx, tx, env, actor.ID, perm.LevelOperate); err != nil {
		return 0, err
	}
	var found, pending, n int
	if err := tx.QueryRowContext(ctx, `WITH visible AS MATERIALIZED (
 SELECT id,acknowledged_at`+inventoryChangeScope+` AND id=ANY($4::text[]) ORDER BY id FOR UPDATE
), reviewed AS (
 UPDATE delivery_live_inventory_events e SET acknowledged_by=$5,acknowledged_at=clock_timestamp()
 FROM visible v WHERE e.id=v.id AND v.acknowledged_at IS NULL RETURNING e.id
) SELECT count(*),count(*) FILTER(WHERE acknowledged_at IS NULL),(SELECT count(*) FROM reviewed) FROM visible`,
		env, req.TargetKey, req.ServiceName, pq.Array(req.EventIDs), cmp.Or(actor.Name, actor.ID)).Scan(&found, &pending, &n); err != nil {
		return 0, err
	}
	if found != len(req.EventIDs) {
		return 0, httpx.ReleaseConflict("变更不属于当前实例，请刷新后核对")
	}
	if pending != n {
		return 0, errors.New("未能完整确认台账外部变更")
	}
	if n > 0 {
		if err := recordSiteAudit(ctx, tx, env, actor.ID, actor.Name, actor.SubjectType, "site.inventory.acknowledge_external", req.TargetKey, map[string]any{
			"targetKey": req.TargetKey, "serviceName": req.ServiceName, "eventIds": req.EventIDs, "acknowledgedCount": n,
		}); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}
