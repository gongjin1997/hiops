package platform

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"

	"liveops/internal/legacymodel"
	"liveops/internal/upgradeartifact"
)

const upgradeLock = 785821901673

type upgradeSelection struct {
	Version        string `json:"version"`
	KittingVersion string `json:"kittingVersion"`
	JSONPath       string `json:"jsonPath"`
	UpdateLiveOps  bool   `json:"updateLiveops"`
	UpdateCSB      bool   `json:"updateCsb"`
}

type upgradeConfirmation struct {
	ProjectID   string `json:"projectId"`
	Stage       string `json:"stage"`
	StageStatus string `json:"stageStatus"`
}

func (s *Server) registerPlatformUpgrade(m *http.ServeMux) {
	m.HandleFunc("GET "+installationAPI+"/checkUpdate", s.platformUpgradeCheck)
	m.HandleFunc("POST "+installationAPI+"/start", s.platformUpgradeStart)
	m.HandleFunc("POST "+installationAPI+"/manualConfirm", s.platformUpgradeConfirm)
	m.HandleFunc("POST "+installationAPI+"/retry/{projectId}", s.platformUpgradeRetry)
}

func platformUpgradeResult(w http.ResponseWriter, r *http.Request, data any, err error) {
	if err == nil {
		legacymodel.Write(w, r, legacymodel.Response{Code: "200", Message: "SUCCESS", Data: data})
		return
	}
	var bad *releaseError
	if errors.As(err, &bad) {
		legacymodel.Write(w, r, legacymodel.Response{Code: "5000", Message: bad.message})
		return
	}
	internalError(w, err)
}

func decodePlatformUpgrade(w http.ResponseWriter, r *http.Request, target any) bool {
	request := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := request.Decode(target); err != nil || request.Decode(new(json.RawMessage)) != io.EOF {
		platformUpgradeResult(w, r, nil, &releaseError{422, "升级请求内容无效"})
		return false
	}
	return true
}

func (s *Server) readPlatformUpgrade() (upgradeartifact.Release, error) {
	rel, err := s.options.Upgrade.Candidate()
	if errors.Is(err, os.ErrNotExist) {
		return rel, &releaseError{404, "未检查到升级版本"}
	}
	if err != nil {
		return rel, &releaseError{422, "离线升级包校验失败"}
	}
	return rel, nil
}

func checkLatestPlatformUpgrade(r *http.Request, tx *sql.Tx, rel upgradeartifact.Release) error {
	var schema int
	err := tx.QueryRowContext(r.Context(), `SELECT max(version) FROM relay_schema_versions`).Scan(&schema)
	if err != nil {
		return err
	}
	if rel.SchemaVersion < schema {
		return &releaseError{409, "升级包数据库版本低于当前系统"}
	}
	var digest string
	err = tx.QueryRowContext(r.Context(), `SELECT digest FROM liveops_platform_installs ORDER BY seq DESC LIMIT 1`).Scan(&digest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if digest == rel.BinaryDigest {
		return &releaseError{409, "此发行已安装"}
	}
	var version string
	err = tx.QueryRowContext(r.Context(), `SELECT version FROM liveops_platform_upgrades WHERE status='success' ORDER BY seq DESC LIMIT 1`).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if upgradeartifact.VersionValue(version) >= upgradeartifact.VersionValue(rel.Version) {
		return &releaseError{409, "升级版本不高于最后安装的发行"}
	}
	return nil
}

func (s *Server) platformUpgradeCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.accountAdmin(w, r)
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
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = requireUpgradeAdmin(r, tx, actor.ID); err == nil {
		err = checkLatestPlatformUpgrade(r, tx, rel)
	}
	if err == nil {
		err = tx.Commit()
	}
	platformUpgradeResult(w, r, portalInput{
		"version": rel.Version, "kittingVersion": rel.Version, "jsonPath": upgradeartifact.ManifestName,
		"numericVersion": upgradeartifact.VersionValue(rel.Version), "updateLiveops": true, "updateCsb": false,
		"description": "可安装的 Go 离线发行", "liveopsApps": "liveops", "schemaVersion": rel.SchemaVersion,
		"sha256": rel.BundleDigest, "binarySha256": rel.BinaryDigest,
	}, err)
}

func (s *Server) platformUpgradeStart(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.accountAdmin(w, r)
	if !ok {
		return
	}
	var selection upgradeSelection
	if !decodePlatformUpgrade(w, r, &selection) {
		return
	}
	rel, err := s.readPlatformUpgrade()
	if err == nil && (selection.Version != rel.Version || selection.KittingVersion != rel.Version ||
		selection.JSONPath != upgradeartifact.ManifestName || !selection.UpdateLiveOps || selection.UpdateCSB) {
		err = &releaseError{422, "请求的版本与已校验的 Go 离线发行不一致"}
	}
	if err != nil {
		platformUpgradeResult(w, r, nil, err)
		return
	}
	data, err := s.startUpgradeAttempt(r, actor.ID, "", rel)
	platformUpgradeResult(w, r, data, err)
}

func (s *Server) platformUpgradeRetry(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.accountAdmin(w, r)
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

func requireUpgradeAdmin(r *http.Request, tx *sql.Tx, actor string) error {
	_, admin, err := lockLocalSession(r, tx, actor, false)
	if err != nil {
		return err
	}
	if !admin {
		return &releaseError{403, "平台管理权限已变更"}
	}
	return nil
}

func (s *Server) startUpgradeAttempt(r *http.Request, actor, retry string, rel upgradeartifact.Release) (portalInput, error) {
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = requireUpgradeAdmin(r, tx, actor); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", upgradeLock); err != nil {
		return nil, err
	}
	if retry != "" {
		var status, digest string
		err = tx.QueryRowContext(ctx, `SELECT status,bundle_digest FROM liveops_platform_upgrades WHERE id=$1`, retry).Scan(&status, &digest)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (status != "fail" || digest != rel.BundleDigest)) {
			return nil, &releaseError{409, "只可重试同一可信发行的失败记录"}
		}
		if err != nil {
			return nil, err
		}
	}
	var id, status, stage, digest string
	err = tx.QueryRowContext(ctx, `SELECT id,status,stage,bundle_digest FROM liveops_platform_upgrades
 WHERE status IN ('waiting','queued','running')`).Scan(&id, &status, &stage, &digest)
	if err == nil {
		if digest != rel.BundleDigest {
			return nil, &releaseError{409, "另一个平台升级正在处理"}
		}
		return upgradeProjectSummary(id, status, stage, rel.Version), tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err = checkLatestPlatformUpgrade(r, tx, rel); err != nil {
		return nil, err
	}
	id = uid()
	const msg = "已校验离线发行，等待人工确认"
	if _, err = tx.ExecContext(ctx, `INSERT INTO liveops_platform_upgrades
 (id,version,schema_version,bundle_digest,binary_digest,requested_by,retry_of,status,stage,message)
 VALUES($1,$2,$3,$4,$5,$6,nullif($7,''),'waiting','manualConfirm',$8)`,
		id, rel.Version, rel.SchemaVersion, rel.BundleDigest, rel.BinaryDigest, actor, retry, msg); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO liveops_platform_upgrade_events(upgrade_id,stage,status,actor,message)
 VALUES($1,'manualConfirm','waiting',$2,$3)`, id, actor, msg); err != nil {
		return nil, err
	}
	return upgradeProjectSummary(id, "waiting", "manualConfirm", rel.Version), tx.Commit()
}

func upgradeProjectSummary(id, status, stage, version string) portalInput {
	visibleStage, stageNumber := "end", 15
	switch stage {
	case "manualConfirm":
		visibleStage, stageNumber = "deployLiveopsCheck", 7
	case "install":
		visibleStage, stageNumber = "liveopsStart", 8
	}
	visibleStatus := status
	if status == "waiting" || status == "queued" {
		visibleStatus = "running"
	}
	return portalInput{"id": id, "projectId": id, "version": version, "kittingVersion": version,
		"status": visibleStatus, "executionStatus": status, "stage": visibleStage, "stageNum": stageNumber,
		"stageStatus": visibleStatus, "updateLiveops": true, "updateCsb": false}
}

func (s *Server) platformUpgradeConfirm(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.accountAdmin(w, r)
	if !ok {
		return
	}
	var in upgradeConfirmation
	if !decodePlatformUpgrade(w, r, &in) {
		return
	}
	confirm := in.StageStatus == "success" && (in.Stage == "install" || in.Stage == "liveopsStart")
	cancel := in.StageStatus == "fail" && (in.Stage == "deployLiveopsCheck" || in.Stage == "liveopsStart")
	if !riskReference.MatchString(in.ProjectID) || (!confirm && !cancel) {
		platformUpgradeResult(w, r, nil, &releaseError{422, "升级阶段或人工决定无效"})
		return
	}
	if cancel {
		platformUpgradeResult(w, r, "success", s.cancelPlatformUpgrade(r, actor.ID, in))
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	const msg = "人工确认完成，等待本地升级执行器接收"
	if err = requireUpgradeAdmin(r, tx, actor.ID); err == nil {
		var id string
		err = tx.QueryRowContext(ctx, `UPDATE liveops_platform_upgrades SET status='queued',stage='install',
 confirmed_by=$2,message=$3,updated_at=clock_timestamp()
 WHERE id=$1 AND status='waiting' AND stage='manualConfirm' RETURNING id`, in.ProjectID, actor.ID, msg).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			err = &releaseError{409, "升级未处于待确认状态"}
		}
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO liveops_platform_upgrade_events(upgrade_id,stage,status,actor,message)
 VALUES($1,'install','queued',$2,$3)`, in.ProjectID, actor.ID, msg)
	}
	if err == nil {
		err = tx.Commit()
	}
	platformUpgradeResult(w, r, "success", err)
}

func (s *Server) cancelPlatformUpgrade(r *http.Request, actor string, in upgradeConfirmation) error {
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = requireUpgradeAdmin(r, tx, actor); err != nil {
		return err
	}
	const message = "管理员已终止未开始替换的升级"
	var id string
	err = tx.QueryRowContext(ctx, `UPDATE liveops_platform_upgrades SET status='fail',stage='end',
 message=$3,updated_at=clock_timestamp(),finished_at=clock_timestamp() WHERE id=$1
 AND ((status='waiting' AND $2='deployLiveopsCheck') OR (status='queued' AND $2='liveopsStart')) RETURNING id`,
		in.ProjectID, in.Stage, message).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return &releaseError{409, "当前阶段无法终止升级"}
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO liveops_platform_upgrade_events(upgrade_id,stage,status,actor,message)
 VALUES($1,'end','fail',$2,$3)`, id, actor, message); err != nil {
		return err
	}
	return tx.Commit()
}
