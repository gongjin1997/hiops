package legacyappmodel

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"
)

const HistoricalDNSReceiptPath = DeployPrefix + "/reconcileImportedDNS"
const historicalDNSDeployID = "originalDNSDeployId"
const historicalDNSTaskType = "createCloudDns"

type historicalDNSSnapshot struct {
	jobRaw, taskRaw []byte
	task            document
}

func (s service) reconcileImportedDNS(r *http.Request, in document) (reply, error) {
	jobID, taskID := in.string("jobId"), in.string("taskId")
	if len(in) != 2 || !validHistoricalEC2ID(jobID) || !validHistoricalEC2ID(taskID) {
		return reply{}, modelError("请提供归档 DNS 作业及步骤编号")
	}
	if s.provider == nil || s.provider.historicalDNS == nil || s.authorizeHistoricalDNS == nil ||
		r.PathValue("project") != s.ingressProject || appID(r) != s.ingressAppID {
		return reply{}, modelError("当前环境尚未登记归档 DNS 详情连接")
	}
	reader := s.provider.historicalDNS
	ctx, app := r.Context(), appID(r)
	initial, err := s.bindHistoricalDNSSnapshot(r, app, jobID, taskID, reader)
	if err != nil {
		return reply{}, err
	}
	if result, ok := confirmedHistoricalDNS(initial.task); ok {
		return reply{Code: "200", Data: result}, nil
	}

	// No transaction spans the network call. Any retry reads this same
	// accepted identifier through the registered detail operation.
	result := reader.detail(ctx, initial.task.string(historicalDNSDeployID), initial.task.string("createBy"))
	result, err = s.recordHistoricalDNS(r, app, jobID, taskID, reader, initial, result)
	if err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Data: result}, nil
}

func (s service) bindHistoricalDNSSnapshot(r *http.Request, app, job, task string, reader *HistoricalDNSReader) (historicalDNSSnapshot, error) {
	tx, err := s.lockWrites(r.Context())
	if err != nil {
		return historicalDNSSnapshot{}, err
	}
	defer tx.Rollback()
	snapshot, err := s.historicalDNSSnapshot(r, tx, app, job, task, reader.connection.SourceApp)
	if err != nil {
		return historicalDNSSnapshot{}, err
	}
	if _, confirmed := confirmedHistoricalDNS(snapshot.task); confirmed {
		return snapshot, nil
	}
	if stored := snapshot.task.string("originalDNSReaderBinding"); stored != "" {
		if stored != reader.binding {
			return historicalDNSSnapshot{}, modelError("归档 DNS 回执的已绑定详情来源与当前登记不一致")
		}
		return snapshot, nil
	}
	if err := tx.QueryRowContext(r.Context(), `UPDATE liveops_deployment_doc
 SET payload=payload || jsonb_build_object('originalDNSReaderBinding',$3::text)
 WHERE (family,id)=($1,$2) RETURNING payload`, taskFamily, task, reader.binding).Scan(&snapshot.taskRaw); err != nil {
		return historicalDNSSnapshot{}, err
	}
	if snapshot.task, err = decodeDocument(snapshot.taskRaw); err != nil {
		return historicalDNSSnapshot{}, err
	}
	if err := tx.Commit(); err != nil {
		return historicalDNSSnapshot{}, err
	}
	return snapshot, nil
}

func (s service) historicalDNSSnapshot(r *http.Request, tx *sql.Tx, app, job, task, source string) (historicalDNSSnapshot, error) {
	var snapshot historicalDNSSnapshot
	allowed, err := s.authorizeHistoricalDNS(r, tx)
	if err != nil {
		return snapshot, err
	}
	if !allowed {
		return snapshot, modelError("核对归档 DNS 步骤需要当前环境管理员权限")
	}
	ctx := r.Context()
	err = tx.QueryRowContext(ctx, `SELECT j.payload,t.payload
 FROM liveops_deployment_doc j JOIN liveops_deployment_doc t ON t.payload->>'jobId'=j.id
 WHERE (j.family,j.id)=($1,$2) AND (t.family,t.id)=($3,$4)
 AND j.payload->>'appId'=$5 AND t.payload->>'appId'=$5
 AND j.payload->>'esImportSourceApp'=$6 AND t.payload->>'esImportSourceApp'=$6
 AND j.payload->>'esImportState'=$7 AND t.payload->>'esImportState'=$7
 AND j.payload->>'esImportDigest' IS NOT NULL AND t.payload->>'esImportDigest' IS NOT NULL
 AND t.payload->>'taskType'=$8 AND j.payload->>'status'='running'`,
		modelJobFamily, job, taskFamily, task, app, source, esImportPending, historicalDNSTaskType).Scan(&snapshot.jobRaw, &snapshot.taskRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return snapshot, modelError("归档 DNS 步骤及所属作业无可核对的受理回执")
	}
	if err != nil {
		return snapshot, err
	}
	snapshot.task, err = decodeDocument(snapshot.taskRaw)
	if err != nil {
		return snapshot, err
	}
	deployID, actor := snapshot.task.string(historicalDNSDeployID), snapshot.task.string("createBy")
	_, recorded := confirmedHistoricalDNS(snapshot.task)
	if !validHistoricalEC2ID(deployID) || !validCSBHeader(actor) || !recorded && snapshot.task.string("status") != "running" {
		return snapshot, modelError("归档 DNS 步骤缺少原受理编号或原操作者")
	}
	claimed, err := historicalDNSReceiptClaimed(ctx, tx, app, source, task, deployID)
	if err == nil && claimed {
		err = modelError("同一 DNS 受理编号已关联另一归档步骤")
	}
	return snapshot, err
}

func historicalDNSReceiptClaimed(ctx context.Context, tx *sql.Tx, app, source, task, deployID string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family=$1 AND id<>$2 AND payload->>'appId'=$3 AND payload->>'esImportSourceApp'=$4
 AND payload->>'originalDNSDeployId'=$5)`, taskFamily, task, app, source, deployID).Scan(&exists)
	return exists, err
}

func confirmedHistoricalDNS(task document) (historicalDNSResult, bool) {
	switch task.string("originalDNSReceipt") {
	case "success":
		return historicalDNSResult{Status: "success", ConfirmedResources: 1}, task.string("status") == "success"
	case "fail":
		return historicalDNSResult{Status: "fail"}, task.string("status") == "fail"
	}
	return historicalDNSResult{}, false
}

func (s service) recordHistoricalDNS(r *http.Request, app, job, task string, reader *HistoricalDNSReader, initial historicalDNSSnapshot, result historicalDNSResult) (historicalDNSResult, error) {
	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return historicalDNSResult{}, err
	}
	defer tx.Rollback()
	current, err := s.historicalDNSSnapshot(r, tx, app, job, task, reader.connection.SourceApp)
	if err != nil {
		return historicalDNSResult{}, err
	}
	if !bytes.Equal(initial.jobRaw, current.jobRaw) ||
		current.task.string("originalDNSReaderBinding") != reader.binding ||
		initial.task.string(historicalDNSDeployID) != current.task.string(historicalDNSDeployID) ||
		initial.task.string("esImportDigest") != current.task.string("esImportDigest") {
		return historicalDNSResult{}, modelError("归档 DNS 回执关联已变更")
	}
	if confirmed, ok := confirmedHistoricalDNS(current.task); ok {
		return confirmed, nil
	}
	if !bytes.Equal(initial.taskRaw, current.taskRaw) {
		return historicalDNSResult{}, modelError("归档 DNS 步骤在核对期间已变更")
	}
	if result.Status != "success" && result.Status != "fail" {
		return result, nil
	}
	now := time.Now().Format(timeFormat)
	current.task["status"], current.task["endDate"], current.task["originalDNSReceipt"] = result.Status, now, result.Status
	if err := saveDocument(ctx, tx, taskFamily, task, current.task); err != nil {
		return historicalDNSResult{}, err
	}
	message := "原 DNS 提供方确认资源创建成功"
	if result.Status == "fail" {
		message = "原 DNS 提供方确认资源创建失败"
	}
	log := uuid()
	err = saveDocument(ctx, tx, taskLogFamily, log, document{"logId": log, "taskId": task, "taskType": historicalDNSTaskType,
		"appId": app, "status": result.Status, "endDate": now, "originalDNSReceipt": true,
		"execResult": []document{{"time": now, "logType": "check deploy", "text": message}}})
	if err != nil {
		return historicalDNSResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return historicalDNSResult{}, err
	}
	s.record(r, "historical.dns-receipt", task)
	return result, nil
}
