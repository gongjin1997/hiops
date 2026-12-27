package release

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func (s *Service) cancelRelease(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project, id := r.PathValue("project"), r.PathValue("release")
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
	if err := AuthorizeChange(ctx, tx, project, actor, "operator"); err != nil {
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
	if err := tx.QueryRowContext(ctx, `SELECT status,cancel_requested FROM release_records WHERE id=$1 AND project_id=$2`, id, project).Scan(&status, &already); err != nil {
		return err
	}
	if already {
		return nil
	}
	if status != "queued" && status != "running" {
		return httpx.ReleaseConflict("发布已结束")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE release_records SET cancel_requested=true,updated_at=clock_timestamp() WHERE id=$1`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
WITH changed AS (
	UPDATE release_tasks SET status='cancelled',message='尚未安装，已取消',updated_at=clock_timestamp()
	WHERE release_id=$1 AND status='queued' AND NOT result_uncertain
	RETURNING id,node_id,progress,message
) INSERT INTO release_events(release_id,task_id,node_id,kind,status,progress,message)
SELECT $1,id,node_id,'task.cancelled','cancelled',progress,message FROM changed`, id); err != nil {
		return err
	}
	if err := addReleaseEvent(ctx, tx, id, "", "", "release.cancel_requested", status, 0, "已登记取消，正在确认在途节点"); err != nil {
		return err
	}
	if err := refreshRelease(ctx, tx, id); err != nil {
		return err
	}
	return audit.Record(ctx, tx, project, actor, "release.cancel", id)
}

// ReleaseActionConfirmRequest is the optional request payload for retrying or rolling back a release (G01).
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

const maxReleaseActionBodyBytes = 256 << 10

// decodeOptionalReleaseActionRequest allows legacy empty/omitted JSON bodies while rejecting
// malformed JSON, unknown fields, non-object payloads, trailing tokens, and oversized bodies
// so invalid input can never silently fall back to operating on every node in the release.
func decodeOptionalReleaseActionRequest(w http.ResponseWriter, r *http.Request) (ReleaseActionConfirmRequest, bool, bool) {
	var body ReleaseActionConfirmRequest
	if r.Body == nil {
		return body, false, true
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxReleaseActionBodyBytes))
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return body, false, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return body, false, true
	}
	if trimmed[0] != '{' {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return body, false, false
	}
	if err := httpx.StrictJSON(bytes.NewReader(trimmed), &body); err != nil {
		if errors.Is(err, httpx.ErrTrailingJSON) {
			httpx.Fail(w, http.StatusBadRequest, "请求包含额外内容")
		} else {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		}
		return body, false, false
	}
	explicitNodes := body.NodeIDs != nil
	if !explicitNodes {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &fields); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
			return body, false, false
		}
		for k := range fields {
			if strings.EqualFold(k, "nodeIds") {
				explicitNodes = true
				break
			}
		}
	}
	return body, explicitNodes, true
}

// normalizeDeriveNodes separates omitted node selection (all eligible nodes) from explicit
// nodeIds input so explicit empty lists or blank/invalid entries fail with 422 instead of
// expanding to the whole release.
func normalizeDeriveNodes(explicit bool, nodes []string) ([]string, bool, error) {
	if !explicit && len(nodes) == 0 {
		return nil, false, nil
	}
	if len(nodes) == 0 {
		return nil, true, releaseFieldError("nodeIds", "请至少选择一个节点")
	}
	picked := make([]string, 0, len(nodes))
	for _, raw := range nodes {
		id := strings.TrimSpace(raw)
		if !ValidReleaseText(id, 128) {
			return nil, true, releaseFieldError("nodeIds", "所选节点编号无效")
		}
		picked = append(picked, id)
	}
	sort.Strings(picked)
	picked = slices.Compact(picked)
	if len(picked) > MaxReleaseNodes {
		return nil, true, releaseFieldError("nodeIds", "最多选择 "+strconv.Itoa(MaxReleaseNodes)+" 个节点")
	}
	return picked, true, nil
}

func (s *Service) deriveRelease(w http.ResponseWriter, r *http.Request, operation string) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	key, err := ReleaseRequestKey(r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	body, explicitNodes, ok := decodeOptionalReleaseActionRequest(w, r)
	if !ok {
		return
	}
	picked, subset, err := normalizeDeriveNodes(explicitNodes, body.NodeIDs)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	project, source := r.PathValue("project"), r.PathValue("release")
	if err := httpx.RequireProductionConfirm(r.Context(), s.DB, project, body.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	id, created, err := s.deriveReleaseTransaction(r.Context(), project, source, actor.ID, operation, key, subset, picked)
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

func (s *Service) DeriveReleaseTransactionForTest(ctx context.Context, project, source, actor, operation, key string, nodes ...string) (string, bool, error) {
	return s.deriveReleaseTransaction(ctx, project, source, actor, operation, key, len(nodes) > 0, nodes)
}

func (s *Service) deriveReleaseTransaction(ctx context.Context, project, source, actor, operation, key string, explicitNodes bool, nodes []string) (string, bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return "", false, err
	}
	if err := AuthorizeChange(ctx, tx, project, actor, "operator"); err != nil {
		return "", false, err
	}
	id, created, err := s.deriveReleaseTx(ctx, tx, project, source, actor, operation, key, explicitNodes, nodes)
	if err != nil || !created {
		return id, created, err
	}
	return id, true, tx.Commit()
}

// DeriveReleaseTx creates a retry or rollback of source inside the caller's
// transaction, which already holds the project lock and checked the actor. A
// retry only takes the nodes that failed or were cancelled. When nodes is not
// empty, only those of them that can take part are acted on (R-11).
func (s *Service) DeriveReleaseTx(ctx context.Context, tx *sql.Tx, project, source, actor, operation, key string, nodes ...string) (string, bool, error) {
	return s.deriveReleaseTx(ctx, tx, project, source, actor, operation, key, len(nodes) > 0, nodes)
}

func (s *Service) deriveReleaseTx(ctx context.Context, tx *sql.Tx, project, source, actor, operation, key string, explicitNodes bool, nodes []string) (string, bool, error) {
	picked, subset, err := normalizeDeriveNodes(explicitNodes, nodes)
	if err != nil {
		return "", false, err
	}
	fingerprintText := operation + ":" + source
	if subset {
		fingerprintText += ":" + strings.Join(picked, ",")
	}
	fingerprint := ReleaseHash([]byte(fingerprintText))
	if existing, err := findReleaseRequest(ctx, tx, project, actor, key, fingerprint); err != nil || existing != "" {
		return existing, false, err
	}
	parent, err := readRelease(tx.QueryRowContext(ctx, `SELECT `+releaseColumns+` FROM release_records WHERE project_id=$1 AND id=$2`, project, source))
	if err != nil {
		return "", false, err
	}
	if parent.Status == "queued" || parent.Status == "running" {
		return "", false, httpx.ReleaseConflict("请等待原发布结束")
	}
	var payloadID = source
	targets, previous, skipped, err := deriveTargets(ctx, tx, parent, operation, subset, picked)
	if err != nil {
		return "", false, err
	}
	if operation == "rollback" {
		payloadID = previous
	}
	payload, err := storedReleasePayload(ctx, tx, project, payloadID)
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
		Name: name, Application: parent.Application, Environment: parent.Environment,
		MaxConcurrentDownloads: parent.MaxConcurrentDownloads, MaxConcurrentInstalls: parent.MaxConcurrentInstalls,
	}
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

func storedReleasePayload(ctx context.Context, tx *sql.Tx, project, id string) (ReleasePayload, error) {
	var p ReleasePayload
	err := tx.QueryRowContext(ctx, `SELECT artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,package_format
FROM release_records WHERE project_id=$1 AND id=$2`, project, id).Scan(&p.ArtifactID, &p.ArtifactName, &p.ArtifactVersion, &p.Filename, &p.SHA256, &p.Size, &p.ConfigVersionID, &p.Config, &p.ConfigSHA256, &p.PackageFormat)
	return p, err
}

// skippedTarget records a node that a retry or rollback left out, with the reason shown in release events.
type skippedTarget struct{ Name, Reason string }

// deriveTargets picks the nodes a retry or rollback can act on. Nodes that cannot take part
// (environment changed, a newer release of the same application is pending or installed,
// the installed version moved on, or a different previous version) are skipped instead of
// failing the whole action; only when no node is left does the action fail.
func deriveTargets(ctx context.Context, tx *sql.Tx, source ReleaseRecord, operation string, subset bool, picked []string) ([]ReleaseTarget, string, []skippedTarget, error) {
	missing := make(map[string]bool, len(picked))
	for _, id := range picked {
		missing[id] = true
	}
	rows, err := tx.QueryContext(ctx, `
SELECT t.node_id,t.id,t.status,COALESCE(t.previous_release_id,''),COALESCE(i.task_id,''),
       EXISTS(SELECT 1 FROM release_tasks q JOIN release_records qr ON qr.id=q.release_id
          WHERE q.node_id=t.node_id AND q.queue_seq>t.queue_seq AND qr.project_id=$4 AND qr.application=$2 AND qr.environment=$3
            AND (q.status IN ('queued','running','succeeded') OR q.result_uncertain))
FROM release_tasks t JOIN release_records r ON r.id=t.release_id AND r.project_id=$4
LEFT JOIN release_installations i ON i.node_id=t.node_id AND i.application=$2 AND i.environment=$3
WHERE t.release_id=$1 ORDER BY t.queue_seq`, source.ID, source.Application, source.Environment, source.ProjectID)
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
		return nil, "", nil, releaseFieldError("nodeIds", "有 "+strconv.Itoa(len(missing))+" 个所选节点不在这次发布里")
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
		if st.environment != source.Environment {
			skip("节点环境已改变")
			continue
		}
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
	next := releaseAggregate(current, cancel, total, queued, running, succeeded, failed, cancelled)
	if _, err := tx.ExecContext(ctx, `UPDATE release_records SET status=$2,updated_at=clock_timestamp() WHERE id=$1`, id, next); err != nil {
		return err
	}
	if next != current {
		return addReleaseEvent(ctx, tx, id, "", "", "release.status", next, 0, "发布状态已更新")
	}
	return nil
}

func ReleaseAggregateForTest(current string, cancel bool, total, queued, running, succeeded, failed, cancelled int) string {
	return releaseAggregate(current, cancel, total, queued, running, succeeded, failed, cancelled)
}

func releaseAggregate(current string, cancel bool, total, queued, running, succeeded, failed, cancelled int) string {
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
