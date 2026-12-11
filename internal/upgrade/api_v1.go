package upgrade

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "system_upgrades",
		Schemas: map[string]any{
			"PlatformUpgradeStatus": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"schemaVersion":       map[string]any{"type": "integer"},
					"currentBuild":        map[string]any{"type": "string"},
					"currentDigest":       map[string]any{"type": "string"},
					"candidateAvailable":  map[string]any{"type": "boolean"},
					"candidateVersion":    map[string]any{"type": "string"},
					"unresolvedLeftovers": map[string]any{"type": "integer"},
					"history":             map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				},
			},
		},
	})
}

// RegisterV1Routes mounts canonical /api/v1/system/upgrades* platform upgrade endpoints (P5-02).
func (s *Service) RegisterV1Routes(m *http.ServeMux, routes *httpx.RouteRegistry, legacyPrefix string) {
	if routes == nil {
		return
	}
	reg := func(method, pattern string, idemp bool, summary string, h http.HandlerFunc) {
		httpx.RegisterAPI(m, routes, legacyPrefix, httpx.RouteSpec{
			Method:     method,
			Pattern:    pattern,
			Permission: perm.PermSystemUpgradeExecute,
			Scope:      httpx.ScopePlatform,
			Idempotent: idemp,
			Tag:        "system",
			Summary:    summary,
		}, h)
	}
	reg(http.MethodGet, "/system/upgrades", false, "获取平台当前版本、离线升级候选包及升级历史列表", s.handleV1UpgradeList)
	reg(http.MethodGet, "/system/upgrades/{id}", false, "获取指定平台升级记录详情与阶段日志", s.handleV1UpgradeDetail)
	reg(http.MethodPost, "/system/upgrades/actions/start", true, "启动离线平台升级候选包准备流程", s.handleV1UpgradeStart)
	reg(http.MethodPost, "/system/upgrades/{id}/actions/confirm", true, "确认平台升级阶段并推进安装队列", s.handleV1UpgradeConfirm)
	reg(http.MethodDelete, "/system/upgrades/{id}", false, "清理已完成的平台升级可见历史记录", s.handleV1UpgradeClear)
}

func (s *Service) handleV1UpgradeList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.AccountAdmin(w, r); !ok {
		return
	}
	ctx := r.Context()
	var schemaVer int
	_ = s.DB.QueryRowContext(ctx, `SELECT coalesce(max(version),0) FROM store_schema_versions`).Scan(&schemaVer)
	var curBuild, curDigest string
	_ = s.DB.QueryRowContext(ctx, `SELECT coalesce(build_version,''), coalesce(digest,'') FROM upgrade_platform_installs ORDER BY seq DESC LIMIT 1`).Scan(&curBuild, &curDigest)
	var unresolvedLeftovers int
	_ = s.DB.QueryRowContext(ctx, `SELECT count(*) FROM upgrade_leftovers WHERE resolved_at IS NULL`).Scan(&unresolvedLeftovers)

	candAvail := false
	candVer := ""
	candMsg := "未检测到离线升级包"
	if rel, err := s.Source.Candidate(); err == nil {
		candAvail = true
		candVer = rel.Version
		candMsg = "检测到可用离线升级包 " + rel.Version
	} else if !errors.Is(err, os.ErrNotExist) {
		candMsg = "离线升级包校验失败：" + err.Error()
	}

	rows, err := s.DB.QueryContext(ctx, `SELECT id, version, status, stage, schema_version, coalesce(binary_digest,''), coalesce(message,''), created_at, finished_at
FROM upgrade_records u WHERE `+visibleUpgrade+` ORDER BY seq DESC LIMIT 100`)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	history := []map[string]any{}
	for rows.Next() {
		var id, ver, status, stage, dig, msg string
		var sv int
		var createdAt sql.NullTime
		var finishedAt sql.NullTime
		if err := rows.Scan(&id, &ver, &status, &stage, &sv, &dig, &msg, &createdAt, &finishedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		item := map[string]any{
			"id":            id,
			"version":       ver,
			"status":        status,
			"stage":         stage,
			"schemaVersion": sv,
			"binaryDigest":  dig,
			"message":       msg,
		}
		if createdAt.Valid {
			item["createdAt"] = createdAt.Time.UTC()
		}
		if finishedAt.Valid {
			item["finishedAt"] = finishedAt.Time.UTC()
		}
		history = append(history, item)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"schemaVersion":       schemaVer,
		"currentBuild":        curBuild,
		"currentDigest":       curDigest,
		"candidateAvailable":  candAvail,
		"candidateVersion":    candVer,
		"candidateMessage":    candMsg,
		"unresolvedLeftovers": unresolvedLeftovers,
		"history":             history,
	})
}

func (s *Service) handleV1UpgradeDetail(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.AccountAdmin(w, r); !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	detail, err := platformUpgradeDetail(tx, r, id, false)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "平台升级记录不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (s *Service) handleV1UpgradeStart(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	rel, err := s.readPlatformUpgrade()
	if err != nil {
		var re *httpx.ReleaseError
		if errors.As(err, &re) {
			httpx.Fail(w, re.Status, re.Message)
			return
		}
		httpx.InternalError(w, err)
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(r.Context(), "SELECT pg_advisory_xact_lock($1)", upgradeLock); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = s.requireUpgradeAdmin(r, tx, actor.ID); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if err = checkLatestPlatformUpgrade(r, tx, rel); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	var active int
	if err = tx.QueryRowContext(r.Context(), `SELECT count(*) FROM upgrade_records WHERE status IN ('waiting','queued','running')`).Scan(&active); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if active > 0 {
		httpx.Fail(w, http.StatusConflict, "已有正在进行的平台升级任务")
		return
	}
	var id string
	if err = tx.QueryRowContext(r.Context(), `INSERT INTO upgrade_records(id,version,schema_version,binary_digest,stage,status,requested_by,message)
VALUES(replace(gen_random_uuid()::text,'-',''),$1,$2,$3,'manualConfirm','waiting',$4,'等待管理员确认安装离线升级包') RETURNING id`,
		rel.Version, rel.SchemaVersion, rel.BinaryDigest, actor.ID).Scan(&id); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if _, err = tx.ExecContext(r.Context(), `INSERT INTO upgrade_events(upgrade_id,stage,status,actor,message) VALUES($1,'manualConfirm','waiting',$2,'已通过离线包校验，等待人工确认')`, id, actor.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = audit.RecordPlatform(r.Context(), tx, audit.Event{
		ActorType:    actor.SubjectType,
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       "system.upgrade.start",
		ResourceType: "upgrade",
		ResourceID:   id,
		Outcome:      "success",
		Detail:       map[string]any{"version": rel.Version, "schemaVersion": rel.SchemaVersion},
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
		"id":            id,
		"version":       rel.Version,
		"schemaVersion": rel.SchemaVersion,
		"status":        "waiting",
		"stage":         "manualConfirm",
	})
}

func (s *Service) handleV1UpgradeConfirm(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(r.Context(), "SELECT pg_advisory_xact_lock($1)", upgradeLock); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = s.requireUpgradeAdmin(r, tx, actor.ID); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	res, err := tx.ExecContext(r.Context(), `UPDATE upgrade_records SET stage='install', status='queued', message='管理员已确认，等待安装执行', updated_at=now()
WHERE id=$1 AND stage='manualConfirm' AND status='waiting'`, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		httpx.Fail(w, http.StatusConflict, "升级任务不存在或不在待确认状态")
		return
	}
	if _, err = tx.ExecContext(r.Context(), `INSERT INTO upgrade_events(upgrade_id,stage,status,actor,message) VALUES($1,'install','queued',$2,'管理员已确认平台升级安装')`, id, actor.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = audit.RecordPlatform(r.Context(), tx, audit.Event{
		ActorType:    actor.SubjectType,
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       "system.upgrade.confirm",
		ResourceType: "upgrade",
		ResourceID:   id,
		Outcome:      "success",
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"id": id, "stage": "install", "status": "queued"})
}

func (s *Service) handleV1UpgradeClear(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if s.CheckClearRisk != nil {
		if err = s.CheckClearRisk(r, tx, actor.ID, id); err != nil {
			httpx.ChangeHTTP(w, err)
			return
		}
	}
	if err = clearUpgradeHistory(tx, r, id, actor.ID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "可清理的已完成升级记录不存在")
			return
		}
		httpx.InternalError(w, err)
		return
	}
	raw, _ := json.Marshal(map[string]any{"clearedId": id})
	var detail map[string]any
	_ = json.Unmarshal(raw, &detail)
	if err = audit.RecordPlatform(r.Context(), tx, audit.Event{
		ActorType:    actor.SubjectType,
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       "system.upgrade.clear",
		ResourceType: "upgrade",
		ResourceID:   id,
		Outcome:      "success",
		Detail:       detail,
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
