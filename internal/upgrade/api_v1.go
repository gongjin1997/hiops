package upgrade

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
	prepare := openapi.OperationOverride{
		SuccessStatus: "202", QueryParameters: []map[string]any{openapi.StringParameter("header", "If-Match", "候选的 candidateETag，保留引号", false)},
		ErrorStatuses: map[string]string{"412": "候选已变更"},
		ResponseTypes: []any{struct {
			Id            string `json:"id"`
			Version       string `json:"version"`
			SchemaVersion int    `json:"schemaVersion"`
			Status        string `json:"status"`
			Stage         string `json:"stage"`
		}{}},
	}
	progress := []any{struct {
		Id     string `json:"id"`
		Stage  string `json:"stage"`
		Status string `json:"status"`
	}{}}
	openapi.RegisterFragment(openapi.Fragment{
		Operations: map[string]openapi.OperationOverride{
			"GET /system/upgrades": {ResponseSchema: "PlatformUpgradeStatus"},
			"GET /system/upgrades/{id}": {ResponseTypes: []any{struct {
				Info map[string]any   `json:"info"`
				Logs []map[string]any `json:"logs"`
			}{}}},
			"POST /system/upgrades/actions/start":        prepare,
			"POST /system/upgrades/{id}/actions/retry":   prepare,
			"POST /system/upgrades/{id}/actions/confirm": {SuccessStatus: "202", ResponseTypes: progress},
			"POST /system/upgrades/{id}/actions/cancel":  {ResponseTypes: progress},
			"DELETE /system/upgrades/{id}": {ResponseTypes: []any{struct {
				Deleted bool   `json:"deleted"`
				Id      string `json:"id"`
			}{}}},
		},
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
					"canceled":        map[string]any{"type": "boolean"},
					"canCancel":       map[string]any{"type": "boolean"},
					"canRetry":        map[string]any{"type": "boolean"},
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
					"candidateSchemaVersion": map[string]any{"type": "integer"},
					"candidateBinaryDigest":  map[string]any{"type": "string"},
					"candidateBundleDigest":  map[string]any{"type": "string"},
					"candidateETag":          map[string]any{"type": "string"},
					"unresolvedLeftovers":    map[string]any{"type": "integer"},
					"history":                map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/PlatformUpgradeHistoryItem"}},
				},
			},
		},
	})
}

// RegisterV1Routes mounts canonical /api/v1/system/upgrades* platform upgrade endpoints (P5-02).
func (s *Service) RegisterV1Routes(m *http.ServeMux, routes *httpx.RouteRegistry) {
	if routes == nil {
		return
	}
	reg := func(method, pattern string, idemp, noBody bool, summary string, h http.HandlerFunc) {
		httpx.RegisterAPI(m, routes, httpx.RouteSpec{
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
	reg(http.MethodPost, "/system/upgrades/{id}/actions/cancel", true, true, "放弃尚在等待确认的升级任务", s.handleV1UpgradeCancel)
	reg(http.MethodPost, "/system/upgrades/{id}/actions/retry", true, true, "重新准备相同发行包的失败升级任务", s.handleV1UpgradeStart)
	reg(http.MethodDelete, "/system/upgrades/{id}", false, false, "清理已完成的平台升级可见历史记录", s.handleV1UpgradeClear)
}

// Pin the reviewed manifest as well as the archive. Reusing a version label
// alone must not transfer approval to a replacement candidate.
func candidateTag(rel Release) string {
	raw, _ := json.Marshal(rel)
	return fmt.Sprintf(`"%x"`, sha256.Sum256(raw))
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

	w.Header().Set("Cache-Control", "private, no-store")
	candAvail := false
	candVer := ""
	candMsg := "未检测到离线升级包"
	rel, err := s.Source.Candidate()
	if err == nil {
		candAvail = true
		candVer = rel.Version
		candMsg = "检测到可用离线升级包 " + rel.Version
	} else if s.Source.Directory == "" && s.Source.TrustedDigest == "" {
		candMsg = "此实例不由升级器托管，请按运行手册升级"
	} else if !errors.Is(err, os.ErrNotExist) {
		candMsg = "离线升级包校验失败，请核对发行信息及文件摘要"
	}

	history := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		item := rec.toV1HistoryItem()
		item["canCancel"] = rec.CanConfirm
		item["canRetry"] = candAvail && rec.V1Status == "fail" && rec.Attempt == rel
		history = append(history, item)
	}

	result := map[string]any{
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
	}
	if candAvail {
		result["candidateSchemaVersion"] = rel.SchemaVersion
		result["candidateBinaryDigest"] = rel.BinaryDigest
		result["candidateBundleDigest"] = rel.BundleDigest
		result["candidateETag"] = candidateTag(rel)
	}
	httpx.WriteJSON(w, http.StatusOK, result)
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
	if tag := r.Header.Get("If-Match"); tag != "" && tag != candidateTag(rel) {
		httpx.Fail(w, http.StatusPreconditionFailed, "候选升级包已变化，请重新检查")
		return
	}
	retry := r.PathValue("id")
	action := "system.upgrade.start"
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
	if retry != "" {
		var eligible bool
		err = tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM upgrade_records u
 WHERE u.id=$1 AND u.status='fail' AND u.run_started_at IS NOT NULL AND u.version=$2 AND u.schema_version=$3
 AND u.bundle_digest=$4 AND u.binary_digest=$5 AND `+visibleUpgrade+`)`,
			retry, rel.Version, rel.SchemaVersion, rel.BundleDigest, rel.BinaryDigest).Scan(&eligible)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !eligible {
			httpx.Fail(w, http.StatusConflict, "只可重试相同可信发行包的失败安装")
			return
		}
		action = "system.upgrade.retry"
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
	if err = tx.QueryRowContext(r.Context(), `INSERT INTO upgrade_records(id,version,schema_version,bundle_digest,binary_digest,stage,status,requested_by,retry_of,message)
VALUES(replace(gen_random_uuid()::text,'-',''),$1,$2,$3,$4,'manualConfirm','waiting',$5,nullif($6,''),'等待管理员确认安装离线升级包') RETURNING id`,
		rel.Version, rel.SchemaVersion, rel.BundleDigest, rel.BinaryDigest, actor.ID, retry).Scan(&id); err != nil {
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
		Action:       action,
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
	s.decideV1Upgrade(w, r, false)
}

func (s *Service) handleV1UpgradeCancel(w http.ResponseWriter, r *http.Request) {
	s.decideV1Upgrade(w, r, true)
}

func (s *Service) decideV1Upgrade(w http.ResponseWriter, r *http.Request, cancel bool) {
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
	stage, status, message := "install", "queued", "管理员已确认，等待安装执行"
	action, code := "system.upgrade.confirm", http.StatusAccepted
	if cancel {
		stage, status, message = "end", "fail", "管理员已放弃升级，未开始安装"
		action, code = "system.upgrade.cancel", http.StatusOK
	}
	res, err := tx.ExecContext(r.Context(), `UPDATE upgrade_records SET stage=$2,status=$3,message=$4,
 confirmed_by=CASE WHEN $5 THEN NULL ELSE $6 END,finished_at=CASE WHEN $5 THEN now() ELSE NULL END,updated_at=now()
 WHERE id=$1 AND stage='manualConfirm' AND status='waiting'`, id, stage, status, message, cancel, actor.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		httpx.Fail(w, http.StatusConflict, "升级任务不存在或不在待确认状态")
		return
	}
	// The legacy record status has no cancellation value. Preserve the
	// decision on the event so readers need not infer it from message text.
	eventStatus := status
	if cancel {
		eventStatus = "canceled"
	}
	if _, err = tx.ExecContext(r.Context(), `INSERT INTO upgrade_events(upgrade_id,stage,status,actor,message) VALUES($1,$2,$3,$4,$5)`, id, stage, eventStatus, actor.ID, message); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = audit.RecordPlatform(r.Context(), tx, audit.Event{
		ActorType:    actor.SubjectType,
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       action,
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
	httpx.WriteJSON(w, code, map[string]any{"id": id, "stage": stage, "status": status})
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
