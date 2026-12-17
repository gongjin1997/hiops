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
	versionSources := []string{
		VersionSourceRelease,
		VersionSourceInstallation,
		VersionSourceRuntime,
		VersionSourceUnrecorded,
	}
	openapi.RegisterFragment(openapi.Fragment{
		Name: "system_upgrades",
		Schemas: map[string]any{
			"PlatformUpgradeHistoryItem": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":              map[string]any{"type": "string"},
					"recordKind":      map[string]any{"type": "string", "enum": []string{RecordKindInstallation, RecordKindUpgrade}},
					"eventType":       map[string]any{"type": "string", "enum": []string{EventTypeFirstInstall, EventTypeUpgrade, EventTypeRollback, EventTypeInstall}},
					"version":         map[string]any{"type": "string"},
					"productVersion":  map[string]any{"type": "string"},
					"versionRecorded": map[string]any{"type": "boolean"},
					"versionSource":   map[string]any{"type": "string", "enum": versionSources},
					"buildVersion":    map[string]any{"type": "string"},
					"status":          map[string]any{"type": "string"},
					"stage":           map[string]any{"type": "string"},
					"schemaVersion":   map[string]any{"type": "integer"},
					"binaryDigest":    map[string]any{"type": "string"},
					"message":         map[string]any{"type": "string"},
					"canConfirm":      map[string]any{"type": "boolean"},
					"canClear":        map[string]any{"type": "boolean"},
					"createdAt":       map[string]any{"type": "string", "format": "date-time"},
					"finishedAt":      map[string]any{"type": "string", "format": "date-time"},
				},
			},
			"PlatformUpgradeStatus": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"schemaVersion":          map[string]any{"type": "integer"},
					"currentVersion":         map[string]any{"type": "string"},
					"currentVersionRecorded": map[string]any{"type": "boolean"},
					"currentVersionSource":   map[string]any{"type": "string", "enum": versionSources},
					"currentBuild":           map[string]any{"type": "string"},
					"currentDigest":          map[string]any{"type": "string"},
					"candidateAvailable":     map[string]any{"type": "boolean"},
					"candidateVersion":       map[string]any{"type": "string"},
					"candidateMessage":       map[string]any{"type": "string"},
					"unresolvedLeftovers":    map[string]any{"type": "integer"},
					"history":                map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/PlatformUpgradeHistoryItem"}},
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
	reg := func(method, pattern string, idemp, noBody bool, summary string, h http.HandlerFunc) {
		httpx.RegisterAPI(m, routes, legacyPrefix, httpx.RouteSpec{
			Method:        method,
			NoRequestBody: noBody,
			Pattern:       pattern,
			Permission:    perm.PermSystemUpgradeExecute,
			Scope:         httpx.ScopePlatform,
			Idempotent:    idemp,
			Tag:           "system",
			Summary:       summary,
		}, h)
	}
	reg(http.MethodGet, "/system/upgrades", false, false, "获取平台当前版本、离线升级候选包及升级历史列表", s.handleV1UpgradeList)
	reg(http.MethodGet, "/system/upgrades/{id}", false, false, "获取指定平台升级记录详情与阶段日志", s.handleV1UpgradeDetail)
	reg(http.MethodPost, "/system/upgrades/actions/start", true, true, "启动离线平台升级候选包准备流程", s.handleV1UpgradeStart)
	reg(http.MethodPost, "/system/upgrades/{id}/actions/confirm", true, true, "确认平台升级阶段并推进安装队列", s.handleV1UpgradeConfirm)
	reg(http.MethodDelete, "/system/upgrades/{id}", false, false, "清理已完成的平台升级可见历史记录", s.handleV1UpgradeClear)
}

func (s *Service) handleV1UpgradeList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.AccountAdmin(w, r); !ok {
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	schemaVer, err := currentSchemaVersionTx(ctx, tx)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var unresolvedLeftovers int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM upgrade_leftovers WHERE resolved_at IS NULL`).Scan(&unresolvedLeftovers); err != nil {
		httpx.InternalError(w, err)
		return
	}

	runningVersion := s.evidencedRunningVersion()
	runningDigest := s.evidencedRunningDigest()

	curVersion := ""
	curVersionRecorded := false
	curVersionSource := VersionSourceUnrecorded
	curBuild := ""
	curDigest := ""
	latestInstall, hasInstall, err := loadLatestPlatformInstall(ctx, tx, schemaVer, runningVersion, runningDigest)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if hasInstall {
		curVersion = latestInstall.ProductVersion
		curVersionRecorded = latestInstall.VersionRecorded
		curVersionSource = latestInstall.VersionSource
		curBuild = latestInstall.BuildVersion
		curDigest = latestInstall.BinaryDigest
	} else if runningVersion != "" {
		curVersion = runningVersion
		curVersionRecorded = true
		curVersionSource = VersionSourceRuntime
	}

	records, err := queryUnifiedHistory(ctx, tx, "", 100, 0, schemaVer, runningVersion, runningDigest)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}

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

	history := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		history = append(history, rec.toV1HistoryItem())
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"schemaVersion":          schemaVer,
		"currentVersion":         curVersion,
		"currentVersionRecorded": curVersionRecorded,
		"currentVersionSource":   curVersionSource,
		"currentBuild":           curBuild,
		"currentDigest":          curDigest,
		"candidateAvailable":     candAvail,
		"candidateVersion":       candVer,
		"candidateMessage":       candMsg,
		"unresolvedLeftovers":    unresolvedLeftovers,
		"history":                history,
	})
}

func (s *Service) handleV1UpgradeDetail(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.AccountAdmin(w, r); !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	detail, err := platformUpgradeDetail(tx, r, id, false)
	if errors.Is(err, sql.ErrNoRows) {
		schemaVer, schemaErr := currentSchemaVersionTx(ctx, tx)
		if schemaErr != nil {
			httpx.InternalError(w, schemaErr)
			return
		}
		rec, installErr := loadVisibleInstallByID(ctx, tx, id, true, schemaVer, s.evidencedRunningVersion(), s.evidencedRunningDigest())
		if errors.Is(installErr, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "平台升级记录不存在")
			return
		}
		if installErr != nil {
			httpx.InternalError(w, installErr)
			return
		}
		detail = httpx.PortalInput{
			"info": rec.toDetailOrLegacyInfo(),
			"logs": rec.installDetailLogs(),
		}
		err = nil
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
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
	if err = tx.QueryRowContext(r.Context(), `INSERT INTO upgrade_records(id,version,schema_version,bundle_digest,binary_digest,stage,status,requested_by,message)
VALUES(replace(gen_random_uuid()::text,'-',''),$1,$2,$3,$4,'manualConfirm','waiting',$5,'等待管理员确认安装离线升级包') RETURNING id`,
		rel.Version, rel.SchemaVersion, rel.BundleDigest, rel.BinaryDigest, actor.ID).Scan(&id); err != nil {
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
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", upgradeLock); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if _, cookieErr := r.Cookie(httpx.SessionCookieName); cookieErr == nil && s.LockLocalSession != nil {
		if err = s.requireUpgradeAdmin(r, tx, actor.ID); err != nil {
			httpx.ChangeHTTP(w, err)
			return
		}
	}
	hiddenInstalls, err := hideUnlinkedInstallation(ctx, tx, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if hiddenInstalls == 0 {
		if err = clearUpgradeHistory(tx, r, id, actor.ID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				httpx.Fail(w, http.StatusNotFound, "可清理的已完成升级记录不存在")
				return
			}
			httpx.InternalError(w, err)
			return
		}
	}
	raw, _ := json.Marshal(map[string]any{"clearedId": id})
	var detail map[string]any
	_ = json.Unmarshal(raw, &detail)
	if err = audit.RecordPlatform(ctx, tx, audit.Event{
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
