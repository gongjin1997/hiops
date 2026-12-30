package release

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func (s *Service) cancelRelease(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	project, id := r.PathValue("environment"), r.PathValue("release")
	if err := s.CancelReleaseTransaction(r.Context(), project, id, actor.ID); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	s.writeReleaseDetail(w, r, id, http.StatusOK)
}

func (s *Service) CancelReleaseTransaction(ctx context.Context, project, id, actor string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return err
	}
	if err := httpx.AuthorizeChange(ctx, tx, project, actor, perm.LevelOperate); err != nil {
		return err
	}
	if err := RequestReleaseCancelTx(ctx, tx, project, id, actor); err != nil {
		return err
	}
	return tx.Commit()
}

// RequestReleaseCancelTx registers a cancel on a queued or running release
// inside the caller's transaction, which already holds the project lock. A
// workflow uses it to stop its own release when the workflow is cancelled.
func RequestReleaseCancelTx(ctx context.Context, tx *sql.Tx, project, id, actor string) error {
	var status string
	var already bool
	if err := tx.QueryRowContext(ctx, `SELECT status,cancel_requested FROM release_records WHERE id=$1 AND environment_id=$2`, id, project).Scan(&status, &already); err != nil {
		return err
	}
	if already {
		return nil
	}
	if status != "queued" && status != "running" {
		return httpx.ReleaseConflict("发布已结束")
	}
	if err := store.RequireOne(tx.ExecContext(ctx, `UPDATE release_records SET cancel_requested=true,updated_at=clock_timestamp() WHERE id=$1`, id)); err != nil {
		return err
	}
	// Running and uncertain tasks still need a terminal report. Every other
	// queued task must be cancelled with exactly one event.
	var complete bool
	if err := tx.QueryRowContext(ctx, `
WITH pending AS (
    SELECT id FROM release_tasks WHERE release_id=$1 AND status='queued' AND NOT result_uncertain
), changed AS (
    UPDATE release_tasks t SET status='cancelled',message='尚未安装，已取消',updated_at=clock_timestamp()
    FROM pending p WHERE t.id=p.id RETURNING t.id,t.node_id,t.progress,t.message
), events AS (
    INSERT INTO release_events(release_id,task_id,node_id,kind,status,progress,message)
    SELECT $1,id,node_id,'task.cancelled','cancelled',progress,message FROM changed RETURNING 1
)
SELECT (SELECT count(*) FROM pending)=(SELECT count(*) FROM events)`, id).Scan(&complete); err != nil {
		return err
	}
	if !complete {
		return store.ErrWriteCount
	}
	if err := addReleaseEvent(ctx, tx, id, "", "", "release.cancel_requested", status, 0, "已登记取消，正在确认在途节点"); err != nil {
		return err
	}
	if err := refreshRelease(ctx, tx, id); err != nil {
		return err
	}
	return audit.Record(ctx, tx, project, actor, "release.cancel", id)
}

// ReleaseActionConfirmRequest 只在省略 nodeIds 时处理全部符合条件的节点。
type ReleaseActionConfirmRequest struct {
	ConfirmEnvironment string   `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行重试或回滚时须填写当前环境名称"`
	NodeIDs            []string `json:"nodeIds,omitempty" label:"只对这些节点执行" desc:"省略此字段时重试所有失败或已取消的节点，或回滚所有可回滚节点。指定时仅操作所选的合格节点。空数组、null、空白编号和发布范围外的编号返回 422。"`
}

func (s *Service) retryRelease(w http.ResponseWriter, r *http.Request) {
	s.deriveRelease(w, r, "retry")
}

func (s *Service) rollbackRelease(w http.ResponseWriter, r *http.Request) {
	s.deriveRelease(w, r, "rollback")
}

// 同一字段不能声明两次。省略 nodeIds 才能选中所有可操作节点，null 与空数组交给字段校验拒绝。
func (b *ReleaseActionConfirmRequest) UnmarshalJSON(raw []byte) error {
	fields, duplicates, ok := httpx.JSONMembers(raw)
	invalid := errors.New("发布操作请求内容无效")
	if !ok || len(duplicates) != 0 {
		return invalid
	}
	var req ReleaseActionConfirmRequest
	for name, value := range fields {
		switch name {
		case "nodeIds":
			if httpx.JSONNull(value) {
				req.NodeIDs = []string{}
			} else if json.Unmarshal(value, &req.NodeIDs) != nil {
				return invalid
			}
		case "confirmEnvironment":
			if httpx.JSONNull(value) || json.Unmarshal(value, &req.ConfirmEnvironment) != nil {
				return invalid
			}
		default:
			return invalid
		}
	}
	*b = req
	return nil
}

func normalizeDeriveNodes(nodes []string) ([]string, error) {
	if nodes == nil {
		return nil, nil
	}
	if len(nodes) == 0 {
		return nil, httpx.ReleaseField("nodeIds", "请至少选择一个节点")
	}
	picked := make([]string, 0, len(nodes))
	for _, raw := range nodes {
		id := strings.TrimSpace(raw)
		if !httpx.ValidText(id, 128) {
			return nil, httpx.ReleaseField("nodeIds", "所选节点编号无效")
		}
		picked = append(picked, id)
	}
	sort.Strings(picked)
	picked = slices.Compact(picked)
	if len(picked) > MaxReleaseNodes {
		return nil, httpx.ReleaseField("nodeIds", "最多选择 "+strconv.Itoa(MaxReleaseNodes)+" 个节点")
	}
	return picked, nil
}

func (s *Service) deriveRelease(w http.ResponseWriter, r *http.Request, operation string) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	key, ok := httpx.ReadIdempotencyKey(w, r, false)
	if !ok {
		return
	}
	var body ReleaseActionConfirmRequest
	if !httpx.DecodeLimit(w, r, &body, 256<<10) {
		return
	}
	project, source := r.PathValue("environment"), r.PathValue("release")
	id, created, err := s.DeriveReleaseTransaction(r.Context(), project, source, actor.ID, operation, key, body)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	s.writeReleaseDetail(w, r, id, status)
}

func (s *Service) DeriveReleaseTransaction(ctx context.Context, project, source, actor, operation, key string, body ReleaseActionConfirmRequest) (string, bool, error) {
	if operation != "retry" && operation != "rollback" {
		return "", false, httpx.ReleaseField("operation", "不支持的发布操作")
	}
	nodes, err := normalizeDeriveNodes(body.NodeIDs)
	if err != nil {
		return "", false, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return "", false, err
	}
	if err := httpx.AuthorizeChange(ctx, tx, project, actor, perm.LevelOperate); err != nil {
		return "", false, err
	}
	if err := httpx.RequireProductionConfirm(ctx, tx, project, body.ConfirmEnvironment); err != nil {
		return "", false, err
	}
	id, created, err := s.deriveReleaseTx(ctx, tx, project, source, actor, operation, key, "", nodes)
	if err != nil || !created {
		return id, created, err
	}
	return id, true, tx.Commit()
}

// RetryInFlowTx 在编排的同一个事务中，只重试未成功的节点。
func (s *Service) RetryInFlowTx(ctx context.Context, tx *sql.Tx, project, source, actor, runID string) (string, error) {
	id, _, err := s.deriveReleaseTx(ctx, tx, project, source, actor, "retry", store.UID(), runID, nil)
	return id, err
}

func (s *Service) deriveReleaseTx(ctx context.Context, tx *sql.Tx, project, source, actor, operation, key, flowRunID string, picked []string) (string, bool, error) {
	fingerprintText := operation + ":" + source
	if picked != nil {
		fingerprintText += ":" + strings.Join(picked, ",")
	}
	fingerprint := store.SHA256Hex([]byte(fingerprintText))
	if existing, err := findReleaseRequest(ctx, tx, project, actor, key, fingerprint); err != nil || existing != "" {
		return existing, false, err
	}
	parent, err := readRelease(ctx, tx, project, source)
	if err != nil {
		return "", false, err
	}
	if parent.Status != "succeeded" && parent.Status != "failed" && parent.Status != "cancelled" {
		return "", false, httpx.ReleaseConflict("请等待原发布结束")
	}
	var payloadID = source
	targets, previous, skipped, err := deriveTargets(ctx, tx, parent, operation, picked)
	if err != nil {
		return "", false, err
	}
	if operation == "rollback" {
		payloadID = previous
	}
	payload, err := s.storedReleasePayload(ctx, tx, project, parent.Application, payloadID)
	if err != nil {
		return "", false, err
	}
	name := "重试 " + parent.Name
	if operation == "rollback" {
		name = "回滚 " + parent.Name
	}
	for len(name) > 160 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	input := ReleaseInput{
		Name: name, Application: parent.Application,
		MaxConcurrentDownloads: parent.MaxConcurrentDownloads, MaxConcurrentInstalls: parent.MaxConcurrentInstalls,
	}
	payload.FlowRunID = flowRunID
	id, err := s.InsertRelease(ctx, tx, project, actor, key, fingerprint, operation, source, input, payload, targets)
	if err != nil {
		return "", false, err
	}
	if len(skipped) > 0 {
		if err := addReleaseEvent(ctx, tx, id, "", "", "release.targets_skipped", "queued", 0, "已跳过 "+strconv.Itoa(len(skipped))+" 个节点："+describeSkippedTargets(skipped)); err != nil {
			return "", false, err
		}
	}
	return id, true, nil
}

func (s *Service) storedReleasePayload(ctx context.Context, tx *sql.Tx, project, application, id string) (ReleasePayload, error) {
	var p ReleasePayload
	err := tx.QueryRowContext(ctx, `SELECT artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,package_format
FROM release_records WHERE environment_id=$1 AND id=$2 AND application=$3`, project, id, application).Scan(&p.ArtifactID, &p.ArtifactName, &p.ArtifactVersion, &p.Filename, &p.SHA256, &p.Size, &p.ConfigVersionID, &p.ConfigSHA256, &p.PackageFormat)
	if err != nil {
		return p, err
	}
	_, _, err = readReleaseConfig(ctx, tx, project, application, p.ConfigVersionID, p.ConfigSHA256, s.CredentialKey)
	if fields, ok := httpx.AsFieldErrors(err); ok {
		return p, fields.ReleaseError()
	}
	return p, err
}

// skippedTarget records a node that a retry or rollback left out, with the reason shown in release events.
type skippedTarget struct{ Name, Reason string }

// deriveTargets picks the nodes a retry or rollback can act on. Nodes that cannot take part
// (taken out of service, a newer release of the same application is pending or installed,
// the installed version moved on, or a different previous version) are skipped instead of
// failing the whole action; only when no node is left does the action fail.
func deriveTargets(ctx context.Context, tx *sql.Tx, source ReleaseRecord, operation string, picked []string) ([]ReleaseTarget, string, []skippedTarget, error) {
	subset := picked != nil
	missing := make(map[string]bool, len(picked))
	for _, id := range picked {
		missing[id] = true
	}
	rows, err := tx.QueryContext(ctx, `
SELECT t.node_id,t.id,t.status,COALESCE(t.previous_release_id,''),COALESCE(i.task_id,''),
       EXISTS(SELECT 1 FROM release_tasks q JOIN release_records qr ON qr.id=q.release_id
          WHERE q.node_id=t.node_id AND q.queue_seq>t.queue_seq AND qr.environment_id=$3 AND qr.application=$2
            AND (q.status IN ('queued','running','succeeded') OR q.result_uncertain))
FROM release_tasks t JOIN release_records r ON r.id=t.release_id AND r.environment_id=$3
LEFT JOIN release_installations i ON i.node_id=t.node_id AND i.application=$2
WHERE t.release_id=$1 ORDER BY t.queue_seq`, source.ID, source.Application, source.ProjectID)
	if err != nil {
		return nil, "", nil, err
	}
	defer rows.Close()
	type candidate struct {
		node, task, status, prior, installed string
		newer                                bool
	}
	var candidates []candidate
	var ids []string
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.node, &c.task, &c.status, &c.prior, &c.installed, &c.newer); err != nil {
			return nil, "", nil, err
		}
		if subset && !missing[c.node] {
			continue
		}
		delete(missing, c.node)
		candidates = append(candidates, c)
		ids = append(ids, c.node)
	}
	if err := rows.Err(); err != nil {
		return nil, "", nil, err
	}
	if len(missing) > 0 {
		return nil, "", nil, httpx.ReleaseField("nodeIds", "有 "+strconv.Itoa(len(missing))+" 个所选节点不在这次发布里")
	}
	states, err := releaseNodeStates(ctx, tx, source.ProjectID, ids)
	if err != nil {
		return nil, "", nil, err
	}
	var targets []ReleaseTarget
	var skipped []skippedTarget
	previous := ""
	for _, c := range candidates {
		st, ok := states[c.node]
		if !ok {
			skipped = append(skipped, skippedTarget{Name: c.node, Reason: "节点不存在"})
			continue
		}
		target := ReleaseTarget{ID: c.node, Name: st.name, Maintenance: st.maintenance}
		status := c.status
		if operation == "retry" && status != "failed" && status != "cancelled" || operation == "rollback" && status != "succeeded" {
			if subset {
				reason := "该节点没有失败或取消"
				if operation == "rollback" {
					reason = "该节点没有安装成功"
				}
				skipped = append(skipped, skippedTarget{Name: target.Name, Reason: reason})
			}
			continue
		}
		skip := func(reason string) { skipped = append(skipped, skippedTarget{Name: target.Name, Reason: reason}) }
		if reason := st.unavailable(); reason != "" {
			skip(reason)
			continue
		}
		if c.newer {
			skip("节点已有更新的同应用发布")
			continue
		}
		if operation == "rollback" {
			if c.prior == "" {
				skip("缺少可回滚的上一版本")
				continue
			}
			if c.installed != c.task {
				skip("节点当前安装已改变")
				continue
			}
			if previous != "" && previous != c.prior {
				skip("上一版本与其他节点不同，请单独回滚")
				continue
			}
			previous, target.ExpectedTask = c.prior, c.task
		}
		targets = append(targets, target)
	}
	if len(targets) == 0 {
		if len(skipped) > 0 {
			return nil, "", nil, httpx.ReleaseConflict("当前发布没有可执行此操作的节点：" + describeSkippedTargets(skipped))
		}
		return nil, "", nil, httpx.ReleaseConflict("当前发布没有可执行此操作的节点")
	}
	return targets, previous, skipped, nil
}

// describeSkippedTargets lists skipped nodes as "名称（原因）", keeping the text short enough for events.
func describeSkippedTargets(skipped []skippedTarget) string {
	const shown = 10
	parts := make([]string, 0, shown+1)
	for i, item := range skipped {
		if i == shown {
			parts = append(parts, "等 "+strconv.Itoa(len(skipped))+" 个节点")
			break
		}
		parts = append(parts, item.Name+"（"+item.Reason+"）")
	}
	return strings.Join(parts, "、")
}

func refreshRelease(ctx context.Context, tx *sql.Tx, id string) error {
	var current string
	var cancel bool
	var total, queued, running, succeeded, failed, cancelled int
	if err := tx.QueryRowContext(ctx, `
SELECT r.status,r.cancel_requested,count(t.id),count(*) FILTER(WHERE t.status='queued'),count(*) FILTER(WHERE t.status='running'),
count(*) FILTER(WHERE t.status='succeeded'),count(*) FILTER(WHERE t.status='failed'),count(*) FILTER(WHERE t.status='cancelled')
FROM release_records r LEFT JOIN release_tasks t ON t.release_id=r.id WHERE r.id=$1 GROUP BY r.id`, id).
		Scan(&current, &cancel, &total, &queued, &running, &succeeded, &failed, &cancelled); err != nil {
		return err
	}
	next := ReleaseAggregate(current, cancel, total, queued, running, succeeded, failed, cancelled)
	// 批次仍可能有排队节点。只有重复汇总终态时才保留原完成时间。
	if next == current && (current == "succeeded" || current == "failed" || current == "cancelled") {
		return nil
	}
	if err := store.RequireOne(tx.ExecContext(ctx, `UPDATE release_records SET status=$2,updated_at=clock_timestamp(),
 started_at=CASE WHEN $3 AND started_at IS NULL THEN clock_timestamp() ELSE started_at END
 WHERE id=$1`, id, next, running > 0)); err != nil {
		return err
	}
	if next != current {
		return addReleaseEvent(ctx, tx, id, "", "", "release.status", next, 0, "发布状态已更新")
	}
	return nil
}

// ReleaseAggregate returns the release status implied by the current task counts.
func ReleaseAggregate(current string, cancel bool, total, queued, running, succeeded, failed, cancelled int) string {
	switch {
	case total == 0:
		return current
	case succeeded == total:
		return "succeeded"
	case running > 0 || queued > 0 && queued < total || queued > 0 && current == "running":
		return "running"
	case queued == total:
		if cancel {
			return "running"
		}
		return "queued"
	case failed > 0:
		return "failed"
	case cancelled > 0:
		return "cancelled"
	default:
		return current
	}
}

func ReleaseConflictIfMissing(err error, message string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.ReleaseConflict(message)
	}
	return err
}

// maxReleaseReportMessage is the longest progress message kept for a node report, in bytes.
const maxReleaseReportMessage = 400

// ConciseReleaseMessage turns a node's progress message into one short line: line breaks, tabs
// and other control characters become spaces, invalid UTF-8 is dropped and the text is cut to
// 400 bytes on a character boundary. A long or multi-line error must not stop the node from
// reporting the result, so the message is tidied rather than rejected.
func ConciseReleaseMessage(message string) string {
	message = strings.ToValidUTF8(message, "")
	message = strings.Join(strings.FieldsFunc(message, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if message == "" {
		return "节点已上报状态"
	}
	if len(message) > maxReleaseReportMessage {
		cut := maxReleaseReportMessage - len("…")
		for cut > 0 && !utf8.RuneStart(message[cut]) {
			cut--
		}
		message = message[:cut] + "…"
	}
	return message
}
