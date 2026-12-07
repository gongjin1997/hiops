package legacyappmodel

import (
	"bytes"
	"database/sql"
	"errors"
	"net/http"
	"time"
)

const HistoricalGaussReceiptPath = DeployPrefix + "/reconcileImportedGauss"

type historicalGaussSnapshot struct {
	jobRaw, taskRaw []byte
	task            document
	logs            []historicalGaussLog
	receiptID       string
}

type historicalGaussLog struct {
	id  string
	raw []byte
	doc document
}

func (s service) reconcileImportedGauss(r *http.Request, in document) (reply, error) {
	jobID, taskID := in.string("jobId"), in.string("taskId")
	if len(in) != 2 || !validHistoricalEC2ID(jobID) || !validHistoricalEC2ID(taskID) {
		return reply{}, modelError("请提供归档 Gauss 作业及步骤编号")
	}
	if s.provider == nil || s.provider.historicalGauss == nil || s.authorizeHistoricalGauss == nil ||
		r.PathValue("project") != s.ingressProject || appID(r) != s.ingressAppID {
		return reply{}, modelError("当前环境尚未登记归档 Gauss 详情连接")
	}
	reader := s.provider.historicalGauss
	initial, err := s.bindHistoricalGauss(r, jobID, taskID, reader)
	if err != nil {
		return reply{}, err
	}
	if status := historicalGaussTerminal(initial.task); status != "" {
		return reply{Code: "200", Data: document{"status": status}}, nil
	}
	source := reader.runtime.connection.SourceApp
	status := reader.detail(r.Context(), initial.receiptID, initial.task.string("createBy"), initial.task.string(historicalGaussTag)+"_"+source)
	status, err = s.recordHistoricalGauss(r, jobID, taskID, reader, initial, status)
	if err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Data: document{"status": status}}, nil
}

func (s service) bindHistoricalGauss(r *http.Request, jobID, taskID string, reader *HistoricalGaussReader) (historicalGaussSnapshot, error) {
	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return historicalGaussSnapshot{}, err
	}
	defer tx.Rollback()
	snapshot, err := s.historicalGaussSnapshot(r, tx, jobID, taskID, reader.runtime.connection.SourceApp)
	if err != nil {
		return historicalGaussSnapshot{}, err
	}
	if bound := snapshot.task.string("originalGaussReaderBinding"); bound != "" {
		if bound != reader.runtime.binding {
			return historicalGaussSnapshot{}, modelError("归档 Gauss 回执的详情来源与当前登记不一致")
		}
		return snapshot, nil
	}
	if err := tx.QueryRowContext(ctx, `UPDATE liveops_deployment_doc
 SET payload=payload || jsonb_build_object('originalGaussReaderBinding',$3::text)
 WHERE (family,id)=($1,$2) RETURNING payload`, taskFamily, taskID, reader.runtime.binding).Scan(&snapshot.taskRaw); err != nil {
		return historicalGaussSnapshot{}, err
	}
	if snapshot.task, err = decodeDocument(snapshot.taskRaw); err != nil {
		return historicalGaussSnapshot{}, err
	}
	return snapshot, tx.Commit()
}

func (s service) historicalGaussSnapshot(r *http.Request, tx *sql.Tx, jobID, taskID, source string) (historicalGaussSnapshot, error) {
	var snapshot historicalGaussSnapshot
	allowed, err := s.authorizeHistoricalGauss(r, tx)
	if err != nil {
		return snapshot, err
	}
	if !allowed {
		return snapshot, modelError("核对归档 Gauss 步骤需要当前环境管理员权限")
	}
	ctx, app := r.Context(), appID(r)
	err = tx.QueryRowContext(ctx, `SELECT j.payload,t.payload
 FROM liveops_deployment_doc j JOIN liveops_deployment_doc t ON t.payload->>'jobId'=j.id
 WHERE (j.family,j.id)=($1,$2) AND (t.family,t.id)=($3,$4)
 AND j.payload->>'appId'=$5 AND t.payload->>'appId'=$5
 AND j.payload->>'esImportSourceApp'=$6 AND t.payload->>'esImportSourceApp'=$6
 AND j.payload->>'esImportState'=$7 AND t.payload->>'esImportState'=$7
 AND j.payload->>'esImportDigest' IS NOT NULL AND t.payload->>'esImportDigest' IS NOT NULL
 AND t.payload->>'taskType'=$8 AND j.payload->>'status'='running'`, modelJobFamily, jobID, taskFamily, taskID,
		app, source, esImportPending, historicalGaussTaskType).Scan(&snapshot.jobRaw, &snapshot.taskRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return snapshot, modelError("归档 Gauss 步骤与父作业无可核对的受理回执")
	}
	if err != nil {
		return snapshot, err
	}
	snapshot.task, err = decodeDocument(snapshot.taskRaw)
	if err != nil {
		return snapshot, err
	}
	job, err := decodeDocument(snapshot.jobRaw)
	if err != nil {
		return snapshot, err
	}
	actor := snapshot.task.string("createBy")
	if !validCSBHeader(actor) || !validHistoricalEC2ID(snapshot.task.string(historicalGaussTag)) ||
		(job.string("createBy") != "" && job.string("createBy") != actor) ||
		(snapshot.task.string("status") != "running" && historicalGaussTerminal(snapshot.task) == "") {
		return snapshot, modelError("归档 Gauss 步骤缺少可核对的原应用、资源标记或操作者")
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc WHERE family=$1
 AND payload->>'taskId'=$2 AND payload->>'taskType'=$3
 AND payload->>'appId'=$4 AND payload->>'esImportSourceApp'=$5 AND payload->>'esImportState'=$6
 AND payload->>'esImportDigest' IS NOT NULL AND payload ? 'originalGaussAcceptedId'
 ORDER BY id LIMIT 101`, taskLogFamily, taskID, historicalGaussTaskType, app, source, esImportPending)
	if err != nil {
		return snapshot, err
	}
	defer rows.Close()
	for rows.Next() {
		var log historicalGaussLog
		if err := rows.Scan(&log.id, &log.raw); err != nil {
			return snapshot, err
		}
		log.doc, err = decodeDocument(log.raw)
		if err != nil {
			return snapshot, err
		}
		id := log.doc.string(historicalGaussID)
		if len(snapshot.logs) >= 100 || !validHistoricalEC2ID(id) || (snapshot.receiptID != "" && snapshot.receiptID != id) {
			return snapshot, modelError("归档 Gauss 受理日志超过上限或编号不一致")
		}
		snapshot.receiptID = id
		snapshot.logs = append(snapshot.logs, log)
	}
	if err := rows.Err(); err != nil {
		return snapshot, err
	}
	if err := rows.Close(); err != nil {
		return snapshot, err
	}
	if snapshot.receiptID == "" {
		return snapshot, modelError("归档 Gauss 步骤缺少原受理日志")
	}
	other, err := historicalGaussReceiptClaimed(ctx, tx, app, source, taskID, snapshot.receiptID)
	if err == nil && other {
		err = modelError("同一 Gauss 受理编号关联了另一归档步骤")
	}
	return snapshot, err
}

func historicalGaussTerminal(task document) string {
	status := task.string("originalGaussReceipt")
	if status == task.string("status") && (status == "success" || status == "fail") {
		return status
	}
	return ""
}

func (s service) recordHistoricalGauss(r *http.Request, jobID, taskID string, reader *HistoricalGaussReader, initial historicalGaussSnapshot, status string) (string, error) {
	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	current, err := s.historicalGaussSnapshot(r, tx, jobID, taskID, reader.runtime.connection.SourceApp)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(initial.jobRaw, current.jobRaw) || initial.receiptID != current.receiptID ||
		current.task.string("originalGaussReaderBinding") != reader.runtime.binding ||
		initial.task.string("esImportDigest") != current.task.string("esImportDigest") {
		return "", modelError("归档 Gauss 回执关联已变更")
	}
	if confirmed := historicalGaussTerminal(current.task); confirmed != "" {
		return confirmed, nil
	}
	if !bytes.Equal(initial.taskRaw, current.taskRaw) || len(initial.logs) != len(current.logs) {
		return "", modelError("归档 Gauss 步骤或受理日志在核对期间已变更")
	}
	for i, before := range initial.logs {
		if before.id != current.logs[i].id || !bytes.Equal(before.raw, current.logs[i].raw) {
			return "", modelError("归档 Gauss 受理日志在核对期间已变更")
		}
	}
	if status != "success" && status != "fail" {
		return status, nil
	}
	now := time.Now().Format(timeFormat)
	current.task["status"], current.task["endDate"], current.task["originalGaussReceipt"] = status, now, status
	if err := saveDocument(ctx, tx, taskFamily, taskID, current.task); err != nil {
		return "", err
	}
	message := "原 Gauss 提供方确认执行成功"
	if status == "fail" {
		message = "原 Gauss 提供方确认执行失败"
	}
	for _, log := range current.logs {
		log.doc["status"], log.doc["endDate"] = status, now
		log.doc["execResult"] = append(log.doc.objects("execResult"), document{"time": now, "logType": "end", "text": message})
		if err := saveDocument(ctx, tx, taskLogFamily, log.id, log.doc); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	s.record(r, "historical.gauss-receipt", taskID)
	return status, nil
}
