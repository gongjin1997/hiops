package saltjob

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/node/salt"
	"hiops/internal/scheduler"
)

// KindSaltRemoteCopy is the unified scheduler task kind for cross-master verified
// file.remote_copy jobs (方案 3.8, 问题 20).
const KindSaltRemoteCopy = "node.salt_remote_copy"

const saltRemoteCopyDocFamily = "salt_remote_copy_t"
const saltRemoteCopyDocTable = "deploy_stack_tasks"

func ValidSaltSelector(value string) bool {
	return salt.ValidTargetSelector(value)
}

type saltRemoteCopyRecord struct {
	JID         string            `json:"jid"`
	Env         string            `json:"env,omitempty"`
	AppID       string            `json:"appId"`
	Actor       string            `json:"actor"`
	Src         string            `json:"src"`
	SrcGrant    string            `json:"srcGrant,omitempty"`
	SrcFileName string            `json:"srcFileName"`
	TgtFileName string            `json:"tgtFileName"`
	Targets     []string          `json:"targets"`
	TargetGrant map[string]string `json:"targetGrants"`
	Statuses    map[string]string `json:"statuses"`
	CreatedAt   string            `json:"createdAt"`
	UpdatedAt   string            `json:"updatedAt"`
}

type saltRemoteCopyPayload struct {
	JID   string `json:"jid"`
	AppID string `json:"appId"`
}

func randomSaltJIDHex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (a originalAgentAPI) SaltCheckAction(w http.ResponseWriter, r *http.Request, scope saltScope, in saltActionInput) {
	if len(in.Args) != 0 || len(in.TargetIPs) != 0 {
		OriginalAgentResult(w, 422, nil, "test.check 不接受额外参数")
		return
	}
	names, err := OriginalSaltTargets(in.Targets)
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	if len(names) == 0 {
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, 200, httpx.PortalInput{"return": []httpx.PortalInput{{}}})
		return
	}

	tx, err := a.OriginalAgentTx(r)
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()

	ctx, env, app := r.Context(), a.server.LegacyProject(), a.server.LegacyAppID()
	allowedLocal := scope.Local()
	var externalTargets []salt.SaltTarget
	externalByName := map[string]salt.SaltTarget{}
	if len(scope.External) > 0 {
		err = a.server.WithSaltFileTables(ctx, tx, func(control string) error {
			for _, name := range names {
				if !ValidSaltSelector(name) {
					return &httpx.ReleaseError{Status: 422, Message: "目标主机格式无效"}
				}
				found, e := salt.SaltTargets(ctx, tx, control, env, app, name)
				if e != nil {
					return e
				}
				if len(found) == 1 {
					if rev, ok := scope.External[found[0].Grant]; ok && rev == found[0].Master.Revision {
						externalTargets = append(externalTargets, found[0])
						externalByName[name] = found[0]
					}
				}
			}
			return nil
		})
		if err != nil {
			OriginalAgentFailure(w, err)
			return
		}
	}

	result := httpx.PortalInput{}
	for _, name := range names {
		hostMap := httpx.PortalInput{}
		if _, isExt := externalByName[name]; isExt {
			result[name] = hostMap
			continue
		}
		node, lookupErr := LookupOriginalAgent(r, tx, env, name)
		switch {
		case errors.Is(lookupErr, sql.ErrNoRows):
			hostMap["local"] = "unregistered"
		case lookupErr != nil:
			OriginalAgentFailure(w, lookupErr)
			return
		case !node.Enabled:
			hostMap["local"] = "rejected"
		case allowedLocal != nil && !allowedLocal[node.ID]:
			hostMap["local"] = "denied"
		case node.Online:
			hostMap["local"] = "ok"
		default:
			hostMap["local"] = "timeout"
		}
		result[name] = hostMap
	}
	_ = tx.Rollback()

	probeCtx, cancel := contextWithSaltDeadline(r)
	defer cancel()
	for _, target := range externalTargets {
		masterKey := fmt.Sprintf("master-%d", target.Master.ID)
		status, _ := a.salt.CheckMinionStatus(probeCtx, target)
		status = salt.NormalizeCheckStatus(status)
		for _, name := range names {
			if matched, ok := externalByName[name]; ok && matched.AssetID == target.AssetID {
				if hm, ok := result[name].(httpx.PortalInput); ok {
					hm[masterKey] = status
				}
			}
		}
	}

	a.server.RecordLegacyAudit(r, "legacy.salt.check", fmt.Sprintf("hosts=%d", len(names)))
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, 200, httpx.PortalInput{"return": result})
}

func (a originalAgentAPI) SaltFileCheckHashAction(w http.ResponseWriter, r *http.Request, scope saltScope, in saltActionInput) {
	if len(in.TargetIPs) != 0 || len(in.Args) != 2 {
		OriginalAgentResult(w, 422, nil, "file.check_hash 需要精确两个参数：[路径, 摘要]")
		return
	}
	filePath := strings.TrimSpace(in.Args[0])
	expectedHash := strings.TrimSpace(in.Args[1])
	if !salt.ValidSaltManagedPath(filePath) || !salt.ValidHashDigest(expectedHash) {
		OriginalAgentResult(w, 422, nil, "file.check_hash 仅允许校验 /opt/hiops/files/ 下文件的合法摘要")
		return
	}
	names, err := OriginalSaltTargets(in.Targets)
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	if len(names) == 0 {
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, 200, httpx.PortalInput{"return": []httpx.PortalInput{{}}})
		return
	}
	tx, err := a.saltFileTx(r)
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()

	ctx, env, app := r.Context(), a.server.LegacyProject(), a.server.LegacyAppID()
	targets := make([]salt.SaltTarget, 0, len(names))
	nameByAsset := map[string]string{}
	err = a.server.WithSaltFileTables(ctx, tx, func(control string) error {
		seen := map[string]bool{}
		for _, name := range names {
			if !ValidSaltSelector(name) {
				return &httpx.ReleaseError{Status: 422, Message: "目标主机格式无效"}
			}
			found, e := salt.SaltTargets(ctx, tx, control, env, app, name)
			if e != nil {
				return e
			}
			if len(found) != 1 {
				return &httpx.ReleaseError{Status: 403, Message: "主机没有当前应用的有效 Salt 归属"}
			}
			t := found[0]
			if rev, ok := scope.External[t.Grant]; !ok || rev != t.Master.Revision {
				return &httpx.ReleaseError{Status: 403, Message: "主机不属于当前票据范围"}
			}
			if seen[t.AssetID] {
				return &httpx.ReleaseError{Status: 422, Message: "目标主机重复"}
			}
			seen[t.AssetID] = true
			targets = append(targets, t)
			nameByAsset[t.AssetID] = name
		}
		return nil
	})
	_ = tx.Rollback()
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}

	probeCtx, cancel := contextWithSaltDeadline(r)
	defer cancel()
	out := httpx.PortalInput{}
	for _, target := range targets {
		ok, checkErr := a.salt.CheckRegisteredFileHash(probeCtx, target, filePath, expectedHash)
		out[nameByAsset[target.AssetID]] = checkErr == nil && ok
	}

	a.server.RecordLegacyAudit(r, "legacy.salt.file_check_hash", filePath)
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, 200, httpx.PortalInput{"return": []httpx.PortalInput{out}})
}

func (a originalAgentAPI) SaltRemoteCopyAction(w http.ResponseWriter, r *http.Request, scope saltScope, in saltActionInput) {
	srcName := strings.TrimSpace(in.Src)
	srcPath := strings.TrimSpace(in.SrcFileName)
	tgtPath := strings.TrimSpace(in.TgtFileName)
	if srcName == "" || !ValidSaltSelector(srcName) {
		OriginalAgentResult(w, 422, nil, "file.remote_copy 缺少合法源主机 src")
		return
	}
	if !salt.ValidSaltManagedPath(srcPath) || !salt.ValidSaltManagedPath(tgtPath) {
		OriginalAgentResult(w, 422, nil, "file.remote_copy 源路径和目标路径均须位于 /opt/hiops/files/ 下")
		return
	}
	targetNames, err := OriginalSaltTargets(in.Targets)
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	if len(targetNames) == 0 {
		OriginalAgentResult(w, 422, nil, "file.remote_copy 至少需要一个目标主机")
		return
	}

	tx, err := a.saltFileTx(r)
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()

	ctx, env, app, actor := r.Context(), a.server.LegacyProject(), a.server.LegacyAppID(), r.Header.Get("userid")
	var srcTarget salt.SaltTarget
	dstTargets := make([]salt.SaltTarget, 0, len(targetNames))
	dstByName := make(map[string]salt.SaltTarget, len(targetNames))

	err = a.server.WithSaltFileTables(ctx, tx, func(control string) error {
		srcFound, e := salt.SaltTargets(ctx, tx, control, env, app, srcName)
		if e != nil {
			return e
		}
		if len(srcFound) != 1 {
			return &httpx.ReleaseError{Status: 403, Message: "源主机未被当前应用纳管"}
		}
		if rev, ok := scope.External[srcFound[0].Grant]; !ok || rev != srcFound[0].Master.Revision {
			return &httpx.ReleaseError{Status: 403, Message: "源主机不属于当前票据范围"}
		}
		srcTarget = srcFound[0]

		seen := map[string]bool{}
		for _, name := range targetNames {
			if !ValidSaltSelector(name) {
				return &httpx.ReleaseError{Status: 422, Message: "目标主机格式无效"}
			}
			found, e := salt.SaltTargets(ctx, tx, control, env, app, name)
			if e != nil {
				return e
			}
			if len(found) != 1 {
				return &httpx.ReleaseError{Status: 403, Message: "目标主机没有当前应用的有效 Salt 归属"}
			}
			t := found[0]
			if rev, ok := scope.External[t.Grant]; !ok || rev != t.Master.Revision {
				return &httpx.ReleaseError{Status: 403, Message: "目标主机不属于当前票据范围"}
			}
			if seen[t.AssetID] {
				return &httpx.ReleaseError{Status: 422, Message: "目标主机重复"}
			}
			seen[t.AssetID] = true
			dstTargets = append(dstTargets, t)
			dstByName[name] = t
		}
		return nil
	})
	_ = tx.Rollback()
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}

	jid := randomSaltJIDHex()
	now := time.Now().UTC().Format(time.RFC3339)
	rec := saltRemoteCopyRecord{
		JID:         jid,
		Env:         env,
		AppID:       app,
		Actor:       actor,
		Src:         srcName,
		SrcGrant:    srcTarget.Grant,
		SrcFileName: srcPath,
		TgtFileName: tgtPath,
		Targets:     append([]string(nil), targetNames...),
		TargetGrant: make(map[string]string, len(targetNames)),
		Statuses:    make(map[string]string, len(targetNames)),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	for _, name := range targetNames {
		rec.TargetGrant[name] = dstByName[name].Grant
		rec.Statuses[name] = "Running"
	}
	if err := saveSaltRemoteCopyRecord(ctx, a.server.DB, rec); err != nil {
		OriginalAgentFailure(w, err)
		return
	}

	// Schedule durable cross-master verified copy on the unified scheduler so
	// restarts never leave records orphaned in Running state (方案 3.8, 问题 20).
	if _, _, err := scheduler.Enqueue(ctx, a.server.controlDB(), scheduler.EnqueueInput{
		Kind:        KindSaltRemoteCopy,
		Env:         env,
		DedupeKey:   "remote-copy:" + jid,
		Payload:     saltRemoteCopyPayload{JID: jid, AppID: app},
		MaxAttempts: 5,
	}); err != nil {
		OriginalAgentFailure(w, err)
		return
	}

	a.server.RecordLegacyAudit(r, "legacy.salt.remote_copy", jid)
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, 200, httpx.PortalInput{"return": []httpx.PortalInput{{"jid": jid, "minions": targetNames}}})
}

// RunSaltRemoteCopyTask executes one scheduled cross-master verified file copy task.
// Safe across restarts: reloads the durable record from PG, re-resolves Salt targets
// from DB, skips targets already settled, and marks remaining targets failed if
// max attempts are exhausted.
func (s *Service) RunSaltRemoteCopyTask(ctx context.Context, task *scheduler.Task) error {
	var p saltRemoteCopyPayload
	if err := json.Unmarshal(task.Payload, &p); err != nil || strings.TrimSpace(p.JID) == "" {
		return task.Fail(ctx, s.controlDB(), errors.New("跨主控复制任务缺少作业编号"))
	}
	app := strings.TrimSpace(p.AppID)
	if app == "" {
		app = s.LegacyAppID()
	}
	var raw []byte
	err := s.DB.QueryRowContext(ctx,
		`SELECT payload FROM `+saltRemoteCopyDocTable+` WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`,
		saltRemoteCopyDocFamily, p.JID, app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return task.CompleteDB(ctx, s.controlDB())
	}
	if err != nil {
		return err
	}
	var record saltRemoteCopyRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return task.Fail(ctx, s.controlDB(), fmt.Errorf("跨主控复制记录格式无效（%s）：%w", p.JID, err))
	}
	pendingNames := make([]string, 0, len(record.Targets))
	for _, n := range record.Targets {
		if record.Statuses[n] == "" || record.Statuses[n] == "Running" {
			pendingNames = append(pendingNames, n)
		}
	}
	if len(pendingNames) == 0 {
		return task.CompleteDB(ctx, s.controlDB())
	}

	setRemainingFail := func(msg string) error {
		for _, n := range pendingNames {
			if record.Statuses[n] == "" || record.Statuses[n] == "Running" {
				record.Statuses[n] = msg
			}
		}
		record.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		return saveSaltRemoteCopyRecord(ctx, s.DB, record)
	}

	env := strings.TrimSpace(record.Env)
	if env == "" {
		env = s.LegacyProject()
	}

	var srcTarget salt.SaltTarget
	dstTargets := make([]salt.SaltTarget, 0, len(pendingNames))
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	resolveErr := s.WithSaltFileTables(ctx, tx, func(control string) error {
		srcFound, e := salt.SaltTargets(ctx, tx, control, env, app, record.Src)
		if e != nil {
			return e
		}
		if len(srcFound) != 1 || (record.SrcGrant != "" && srcFound[0].Grant != record.SrcGrant) {
			return errors.New("源主机归属已变化或不可用")
		}
		srcTarget = srcFound[0]
		for _, name := range pendingNames {
			found, e := salt.SaltTargets(ctx, tx, control, env, app, name)
			if e != nil {
				return e
			}
			if len(found) != 1 || (record.TargetGrant[name] != "" && found[0].Grant != record.TargetGrant[name]) {
				return fmt.Errorf("目标主机 %s 归属已变化或不可用", name)
			}
			dstTargets = append(dstTargets, found[0])
		}
		return nil
	})
	_ = tx.Rollback()
	if resolveErr != nil {
		if task.MaxAttempts > 0 && task.Attempt >= task.MaxAttempts {
			_ = setRemainingFail("Fail:" + resolveErr.Error())
		}
		return resolveErr
	}

	backend := s.RegisteredSalt()
	exists, existsErr := backend.RegisteredFileExists(ctx, srcTarget, record.SrcFileName)
	if existsErr != nil {
		if task.MaxAttempts > 0 && task.Attempt >= task.MaxAttempts {
			_ = setRemainingFail("Fail:检查源文件是否存在," + existsErr.Error())
		}
		return fmt.Errorf("跨主控复制 %s 检查源文件失败: %w", p.JID, existsErr)
	}
	if !exists {
		if err := setRemainingFail("Fail:file.file_exists is false"); err != nil {
			return err
		}
		return task.CompleteDB(ctx, s.controlDB())
	}
	payload, digest, collectErr := backend.CollectRegisteredFileForRemoteCopy(ctx, srcTarget, record.SrcFileName)
	if collectErr != nil {
		if task.MaxAttempts > 0 && task.Attempt >= task.MaxAttempts {
			_ = setRemainingFail("Fail:源主机文件读取失败," + collectErr.Error())
		}
		return fmt.Errorf("跨主控复制 %s 读取源文件失败: %w", p.JID, collectErr)
	}
	for i, dst := range dstTargets {
		name := pendingNames[i]
		if writeErr := backend.WriteRegisteredFileBytes(ctx, dst, record.TgtFileName, payload, digest); writeErr != nil {
			record.Statuses[name] = "Fail:目标主机写入失败," + writeErr.Error()
		} else {
			record.Statuses[name] = "Success"
		}
	}
	record.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := saveSaltRemoteCopyRecord(ctx, s.DB, record); err != nil {
		return err
	}
	return task.CompleteDB(ctx, s.controlDB())
}

func saveSaltRemoteCopyRecord(ctx context.Context, db *sql.DB, rec saltRemoteCopyRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO `+saltRemoteCopyDocTable+`(family,id,payload) VALUES($1,$2,$3::jsonb)
 ON CONFLICT (family,id) DO UPDATE SET payload=excluded.payload`, saltRemoteCopyDocFamily, rec.JID, string(raw))
	return err
}

func (a originalAgentAPI) lookupRemoteCopyJID(r *http.Request, scope saltScope, jid string) (httpx.PortalInput, bool, error) {
	var raw []byte
	err := a.server.DB.QueryRowContext(r.Context(),
		`SELECT payload FROM `+saltRemoteCopyDocTable+` WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`,
		saltRemoteCopyDocFamily, jid, a.server.LegacyAppID()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	var rec saltRemoteCopyRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, true, err
	}
	actor := r.Header.Get("userid")
	if rec.Actor != actor && r.Header.Get("X-HiOPS-Role") != "admin" {
		return nil, true, &httpx.ReleaseError{Status: 403, Message: "无权查询此远程文件复制任务"}
	}
	out := httpx.PortalInput{}
	for _, name := range rec.Targets {
		grant := rec.TargetGrant[name]
		if _, ok := scope.External[grant]; !ok {
			return nil, true, &httpx.ReleaseError{Status: 403, Message: "当前票据未授权此作业的所有主机"}
		}
		out[name] = rec.Statuses[name]
	}
	return httpx.PortalInput{"return": []httpx.PortalInput{out}}, true, nil
}
