package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const historicalGaussTaskType = "gaussOp"
const historicalGaussTag = "originalGaussResourceTag"
const historicalGaussID = "originalGaussAcceptedId"
const historicalGaussLogPrefix = "高斯请求调用成功->"

func gaussImportedTag(raw string) string {
	body, _ := decodeESImportObject([]byte(raw))
	if tag := body.string("resourceTag"); validHistoricalEC2ID(tag) {
		return tag
	}
	return ""
}

func projectGaussImportLog(dst, src document) error {
	if dst.string("taskType") != historicalGaussTaskType || dst.string("status") != "running" ||
		!validHistoricalEC2ID(dst.string("taskId")) {
		return errors.New("归档 Gauss 原日志必须属于已受理的步骤")
	}
	var id, timestamp string
	for _, row := range src.objects("execResult") {
		if row.string("logType") != "gaussDb" {
			continue
		}
		value, matches := strings.CutPrefix(row.string("text"), historicalGaussLogPrefix)
		at := row.string("time")
		_, timeErr := time.Parse(timeFormat, at)
		if !matches || !validHistoricalEC2ID(value) || timeErr != nil || (id != "" && id != value) {
			return errors.New("归档 Gauss 受理日志冲突或格式无效")
		}
		id, timestamp = value, at
	}
	if id == "" {
		return errors.New("归档 Gauss 原日志缺少受理编号")
	}
	for key := range dst {
		switch key {
		case "appId", "createBy", "logId", "taskId", "taskType", "status":
		default:
			delete(dst, key)
		}
	}
	dst[historicalGaussID] = id
	dst["execResult"] = []document{{"time": timestamp, "logType": "gaussDb", "text": "原 Gauss 请求已受理"}}
	return nil
}

func (r *esImportRelations) resolveGaussLog(ctx context.Context, tx *sql.Tx, h *esImportHit) error {
	task, err := r.lookup(ctx, tx, esImportKey{taskFamily, h.doc.string("taskId")})
	if err != nil || task == nil || task.doc.string("taskType") != historicalGaussTaskType ||
		task.doc.string(historicalGaussTag) == "" || task.sourceApp == "" ||
		(h.sourceApp != "" && h.sourceApp != task.sourceApp) ||
		(h.doc.string("createBy") != "" && h.doc.string("createBy") != task.doc.string("createBy")) {
		return esImportError(h, "原 Gauss 受理日志缺少明确的步骤归属")
	}
	job, err := r.lookup(ctx, tx, esImportKey{modelJobFamily, task.doc.string("jobId")})
	if err != nil || job == nil || job.sourceApp != task.sourceApp ||
		!validCSBHeader(task.doc.string("createBy")) ||
		(job.doc.string("createBy") != "" && job.doc.string("createBy") != task.doc.string("createBy")) {
		return esImportError(h, "原 Gauss 受理日志的作业或原操作者不一致")
	}
	id := h.doc.string(historicalGaussID)
	claim := esImportKey{historicalGaussID, task.sourceApp + "\x00" + id}
	if existing := r.claims[claim]; existing != nil && existing.doc.string("taskId") != task.key.id {
		return esImportError(h, "同一 Gauss 受理编号关联了另一原步骤")
	}
	r.claims[claim] = h
	other, err := historicalGaussReceiptClaimed(ctx, tx, r.app, task.sourceApp, task.key.id, id)
	if err != nil {
		return err
	}
	if other {
		return esImportError(h, "原 Gauss 受理日志与已归档的步骤冲突")
	}
	h.sourceApp = task.sourceApp
	return nil
}

func historicalGaussReceiptClaimed(ctx context.Context, tx *sql.Tx, app, source, task, receiptID string) (bool, error) {
	var other bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'esImportSourceApp'=$3
 AND payload->>'originalGaussAcceptedId'=$4 AND payload->>'taskId'<>$5)`, taskLogFamily, app, source, receiptID, task).Scan(&other)
	return other, err
}
