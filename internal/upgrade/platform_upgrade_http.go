package upgrade

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

var upgradeRefPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

const upgradeLock = 785821901673

type upgradeSelection struct {
	Version        string `json:"version"`
	KittingVersion string `json:"kittingVersion"`
	JSONPath       string `json:"jsonPath"`
	UpdatePlatform bool   `json:"-"`
	UpdateExternal bool   `json:"-"`
}

func (u *upgradeSelection) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	readString := func(key string, dst *string) error {
		v, ok := fields[key]
		if !ok {
			return nil
		}
		return json.Unmarshal(v, dst)
	}
	readBool := func(key string, dst *bool) error {
		v, ok := fields[key]
		if !ok {
			return nil
		}
		return json.Unmarshal(v, dst)
	}
	for _, fn := range []func() error{
		func() error { return readString("version", &u.Version) },
		func() error { return readString("kittingVersion", &u.KittingVersion) },
		func() error { return readString("jsonPath", &u.JSONPath) },
		func() error { return readBool(httpx.LegacyUpgradeFieldUpdate, &u.UpdatePlatform) },
		func() error { return readBool(httpx.LegacyUpgradeFieldExternal, &u.UpdateExternal) },
	} {
		if err := fn(); err != nil {
			return err
		}
	}
	return nil
}

type upgradeConfirmation struct {
	ProjectID   string `json:"projectId"`
	Stage       string `json:"stage"`
	StageStatus string `json:"stageStatus"`
}

func (s *Service) registerPlatformUpgrade(m *http.ServeMux) {
	m.HandleFunc("GET "+InstallationAPI+"/checkUpdate", s.platformUpgradeCheck)
	m.HandleFunc("POST "+InstallationAPI+"/start", s.platformUpgradeStart)
	m.HandleFunc("POST "+InstallationAPI+"/manualConfirm", s.platformUpgradeConfirm)
	m.HandleFunc("POST "+InstallationAPI+"/retry/{projectId}", s.platformUpgradeRetry)
}

func platformUpgradeResult(w http.ResponseWriter, r *http.Request, data any, err error) {
	if err == nil {
		wire.Write(w, r, wire.Response{Code: "200", Message: "SUCCESS", Data: data})
		return
	}
	var bad *httpx.ReleaseError
	if errors.As(err, &bad) {
		wire.Write(w, r, wire.Response{Code: "5000", Message: bad.Message})
		return
	}
	httpx.InternalError(w, err)
}

func decodePlatformUpgrade(w http.ResponseWriter, r *http.Request, target any) bool {
	request := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := request.Decode(target); err != nil || request.Decode(new(json.RawMessage)) != io.EOF {
		platformUpgradeResult(w, r, nil, &httpx.ReleaseError{Status: 422, Message: "升级请求内容无效"})
		return false
	}
	return true
}

func (s *Service) readPlatformUpgrade() (Release, error) {
	rel, err := s.Source.Candidate()
	if errors.Is(err, os.ErrNotExist) {
		return rel, &httpx.ReleaseError{Status: 404, Message: "未检查到升级版本"}
	}
	if err != nil {
		return rel, &httpx.ReleaseError{Status: 422, Message: "离线升级包校验失败"}
	}
	return rel, nil
}

func checkLatestPlatformUpgrade(r *http.Request, tx *sql.Tx, rel Release) error {
	var schema int
	err := tx.QueryRowContext(r.Context(), `SELECT max(version) FROM relay_schema_versions`).Scan(&schema)
	if err != nil {
		return err
	}
	if rel.SchemaVersion < schema {
		return &httpx.ReleaseError{Status: 409, Message: "升级包数据库版本低于当前系统"}
	}
	var digest string
	err = tx.QueryRowContext(r.Context(), `SELECT digest FROM `+store.LegacyTablePrefix+`platform_installs ORDER BY seq DESC LIMIT 1`).Scan(&digest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if digest == rel.BinaryDigest {
		return &httpx.ReleaseError{Status: 409, Message: "此发行已安装"}
	}
	var version string
	err = tx.QueryRowContext(r.Context(), `SELECT version FROM `+store.LegacyTablePrefix+`platform_upgrades WHERE status='success' ORDER BY seq DESC LIMIT 1`).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if VersionValue(version) >= VersionValue(rel.Version) {
		return &httpx.ReleaseError{Status: 409, Message: "升级版本不高于最后安装的发行"}
	}
	return nil
}

func (s *Service) platformUpgradeCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	rel, err := s.readPlatformUpgrade()
	if err != nil {
		platformUpgradeResult(w, r, nil, err)
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = s.requireUpgradeAdmin(r, tx, actor.ID); err == nil {
		err = checkLatestPlatformUpgrade(r, tx, rel)
	}
	if err == nil {
		err = tx.Commit()
	}
	platformUpgradeResult(w, r, httpx.PortalInput{
		"version": rel.Version, "kittingVersion": rel.Version, "jsonPath": ManifestName,
		"numericVersion": VersionValue(rel.Version), httpx.LegacyUpgradeFieldUpdate: true, httpx.LegacyUpgradeFieldExternal: false,
		"description": "可安装的 Go 离线发行", httpx.LegacyUpgradeFieldApps: httpx.LegacyUpgradeAppValue, "schemaVersion": rel.SchemaVersion,
		"sha256": rel.BundleDigest, "binarySha256": rel.BinaryDigest,
	}, err)
}

func (s *Service) platformUpgradeStart(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	var selection upgradeSelection
	if !decodePlatformUpgrade(w, r, &selection) {
		return
	}
	rel, err := s.readPlatformUpgrade()
	if err == nil && (selection.Version != rel.Version || selection.KittingVersion != rel.Version ||
		selection.JSONPath != ManifestName || !selection.UpdatePlatform || selection.UpdateExternal) {
		err = &httpx.ReleaseError{Status: 422, Message: "请求的版本与已校验的 Go 离线发行不一致"}
	}
	if err != nil {
		platformUpgradeResult(w, r, nil, err)
		return
	}
	data, err := s.startUpgradeAttempt(r, actor.ID, "", rel)
	platformUpgradeResult(w, r, data, err)
}

func (s *Service) platformUpgradeRetry(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	rel, err := s.readPlatformUpgrade()
	if err != nil {
		platformUpgradeResult(w, r, nil, err)
		return
	}
	data, err := s.startUpgradeAttempt(r, actor.ID, r.PathValue("projectId"), rel)
	platformUpgradeResult(w, r, data, err)
}

func (s *Service) requireUpgradeAdmin(r *http.Request, tx *sql.Tx, actor string) error {
	_, admin, err := s.LockLocalSession(r, tx, actor, false)
	if err != nil {
		return err
	}
	if !admin {
		return &httpx.ReleaseError{Status: 403, Message: "平台管理权限已变更"}
	}
	return nil
}

func (s *Service) startUpgradeAttempt(r *http.Request, actor, retry string, rel Release) (httpx.PortalInput, error) {
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = s.requireUpgradeAdmin(r, tx, actor); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", upgradeLock); err != nil {
		return nil, err
	}
	if retry != "" {
		var status, digest string
		err = tx.QueryRowContext(ctx, `SELECT status,bundle_digest FROM `+store.LegacyTablePrefix+`platform_upgrades WHERE id=$1`, retry).Scan(&status, &digest)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (status != "fail" || digest != rel.BundleDigest)) {
			return nil, &httpx.ReleaseError{Status: 409, Message: "只可重试同一可信发行的失败记录"}
		}
		if err != nil {
			return nil, err
		}
	}
	var id, status, stage, digest string
	err = tx.QueryRowContext(ctx, `SELECT id,status,stage,bundle_digest FROM `+store.LegacyTablePrefix+`platform_upgrades
 WHERE status IN ('waiting','queued','running')`).Scan(&id, &status, &stage, &digest)
	if err == nil {
		if digest != rel.BundleDigest {
			return nil, &httpx.ReleaseError{Status: 409, Message: "另一个平台升级正在处理"}
		}
		return upgradeProjectSummary(id, status, stage, rel.Version), tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err = checkLatestPlatformUpgrade(r, tx, rel); err != nil {
		return nil, err
	}
	id = store.UID()
	const msg = "已校验离线发行，等待人工确认"
	if _, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`platform_upgrades
 (id,version,schema_version,bundle_digest,binary_digest,requested_by,retry_of,status,stage,message)
 VALUES($1,$2,$3,$4,$5,$6,nullif($7,''),'waiting','manualConfirm',$8)`,
		id, rel.Version, rel.SchemaVersion, rel.BundleDigest, rel.BinaryDigest, actor, retry, msg); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`platform_upgrade_events(upgrade_id,stage,status,actor,message)
 VALUES($1,'manualConfirm','waiting',$2,$3)`, id, actor, msg); err != nil {
		return nil, err
	}
	return upgradeProjectSummary(id, "waiting", "manualConfirm", rel.Version), tx.Commit()
}

func upgradeProjectSummary(id, status, stage, version string) httpx.PortalInput {
	visibleStage, stageNumber := "end", 15
	switch stage {
	case "manualConfirm":
		visibleStage, stageNumber = httpx.LegacyUpgradeStageCheck, 7
	case "install":
		visibleStage, stageNumber = httpx.LegacyUpgradeStageStart, 8
	}
	visibleStatus := status
	if status == "waiting" || status == "queued" {
		visibleStatus = "running"
	}
	return httpx.PortalInput{"id": id, "projectId": id, "version": version, "kittingVersion": version,
		"status": visibleStatus, "executionStatus": status, "stage": visibleStage, "stageNum": stageNumber,
		"stageStatus": visibleStatus, httpx.LegacyUpgradeFieldUpdate: true, httpx.LegacyUpgradeFieldExternal: false}
}

func (s *Service) platformUpgradeConfirm(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	var in upgradeConfirmation
	if !decodePlatformUpgrade(w, r, &in) {
		return
	}
	confirm := in.StageStatus == "success" && (in.Stage == "install" || in.Stage == httpx.LegacyUpgradeStageStart)
	cancel := in.StageStatus == "fail" && (in.Stage == httpx.LegacyUpgradeStageCheck || in.Stage == httpx.LegacyUpgradeStageStart)
	if !upgradeRefPattern.MatchString(in.ProjectID) || (!confirm && !cancel) {
		platformUpgradeResult(w, r, nil, &httpx.ReleaseError{Status: 422, Message: "升级阶段或人工决定无效"})
		return
	}
	if cancel {
		platformUpgradeResult(w, r, "success", s.cancelPlatformUpgrade(r, actor.ID, in))
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	const msg = "人工确认完成，等待本地升级执行器接收"
	if err = s.requireUpgradeAdmin(r, tx, actor.ID); err == nil {
		var id string
		err = tx.QueryRowContext(ctx, `UPDATE `+store.LegacyTablePrefix+`platform_upgrades SET status='queued',stage='install',
 confirmed_by=$2,message=$3,updated_at=clock_timestamp()
 WHERE id=$1 AND status='waiting' AND stage='manualConfirm' RETURNING id`, in.ProjectID, actor.ID, msg).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			err = &httpx.ReleaseError{Status: 409, Message: "升级未处于待确认状态"}
		}
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`platform_upgrade_events(upgrade_id,stage,status,actor,message)
 VALUES($1,'install','queued',$2,$3)`, in.ProjectID, actor.ID, msg)
	}
	if err == nil {
		err = tx.Commit()
	}
	platformUpgradeResult(w, r, "success", err)
}

func (s *Service) cancelPlatformUpgrade(r *http.Request, actor string, in upgradeConfirmation) error {
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.requireUpgradeAdmin(r, tx, actor); err != nil {
		return err
	}
	const message = "管理员已终止未开始替换的升级"
	var id string
	err = tx.QueryRowContext(ctx, `UPDATE `+store.LegacyTablePrefix+`platform_upgrades SET status='fail',stage='end',
 message=$3,updated_at=clock_timestamp(),finished_at=clock_timestamp() WHERE id=$1
 AND ((status='waiting' AND $2='`+httpx.LegacyUpgradeStageCheck+`') OR (status='queued' AND $2='`+httpx.LegacyUpgradeStageStart+`')) RETURNING id`,
		in.ProjectID, in.Stage, message).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return &httpx.ReleaseError{Status: 409, Message: "当前阶段无法终止升级"}
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`platform_upgrade_events(upgrade_id,stage,status,actor,message)
 VALUES($1,'end','fail',$2,$3)`, id, actor, message); err != nil {
		return err
	}
	return tx.Commit()
}
