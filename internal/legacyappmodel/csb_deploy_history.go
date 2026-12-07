package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Recover only the job ID. Keeping it outside the original projection digest
// lets an unchanged archive enrich a row imported before this receipt was read.
const historicalCSBDeployCandidate = "esImportCSBDeployCandidate"

func wrappedCSBDeploymentJobID(raw any) (string, error) {
	receipt := csbObject(raw)
	rawWrapped, hasWrapped := receipt["data"]
	top, hasTop := receipt["jobId"].(string)
	if !hasWrapped {
		if !hasTop || !validHistoricalEC2ID(top) || receipt["job_id"] != nil || receipt["taskId"] != nil ||
			receipt["code"] != nil && receipt.string("code") != "200" {
			return "", nil
		}
		return top, nil
	}
	wrapped, ok := rawWrapped.(string)
	if !ok || wrapped == "" {
		if hasTop {
			return "", errors.New("原 CSB 部署回执含矛盾的编号或包装")
		}
		return "", nil
	}
	inner, err := decodeESImportObject([]byte(wrapped))
	if hasTop {
		return "", errors.New("原 CSB 部署回执含矛盾的编号或包装")
	}
	if err != nil || inner.string("code") != "200" {
		return "", nil
	}
	job, ok := inner["jobId"].(string)
	if !ok || !validHistoricalEC2ID(job) {
		return "", nil
	}
	if _, ambiguous := inner["job_id"]; ambiguous || len(receipt) != 1 {
		return "", errors.New("原 CSB 部署回执含矛盾的编号或包装")
	}
	return job, nil
}

func saveCSBDeploymentImportReference(ctx context.Context, tx *sql.Tx, app string, hit *esImportHit) error {
	if hit.csbDeployJob == "" {
		return nil
	}
	var previous sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT payload->>$6::text FROM liveops_deployment_doc
		WHERE family=$1 AND id=$2 AND payload->>'appId'=$3
		AND payload->>'esImportSourceApp'=$4 AND payload->>'esImportDigest'=$5 FOR UPDATE`,
		resourceTaskFamily, hit.key.id, app, hit.sourceApp, hit.doc.string("esImportDigest"),
		historicalCSBDeployCandidate).Scan(&previous)
	if err != nil {
		return esImportDatabaseError(err)
	}
	if previous.Valid {
		if previous.String != hit.csbDeployJob {
			return esImportError(hit, "与已存原 CSB 部署回执冲突")
		}
		return nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE liveops_deployment_doc
		SET payload = payload || jsonb_build_object($3::text,$4::text)
		WHERE family=$1 AND id=$2`, resourceTaskFamily, hit.key.id, historicalCSBDeployCandidate, hit.csbDeployJob)
	if err != nil {
		return esImportDatabaseError(err)
	}
	return nil
}

func csbDeploymentHistoryMatches(app string, order, step, job document) bool {
	source := order.string("esImportSourceApp")
	actor, model, region := order.string("createBy"), order.string("deployAppId"), order.string("deployConfId")
	jobID := step.string(historicalCSBDeployCandidate)
	return validHistoricalEC2ID(source) && actor != "" && validHistoricalEC2ID(model) && region != "" &&
		validHistoricalEC2ID(order.string("id")) && validHistoricalEC2ID(step.string("taskId")) &&
		validHistoricalEC2ID(jobID) &&
		order.string("appId") == app && step.string("appId") == app && job.string("appId") == app &&
		step.string("esImportSourceApp") == source && job.string("esImportSourceApp") == source &&
		order.string("esImportDigest") != "" && step.string("esImportDigest") != "" && job.string("esImportDigest") != "" &&
		step.string("taskType") == "deployApp" && step.string("opsId") == order.string("id") &&
		step.string("esImportReceiptID") == "" && step.string("esImportReceiptFamily") == "" &&
		step.string("createBy") == actor && job.string("createBy") == actor &&
		job.string("jobId") == jobID && job.string("amId") == model && job.string("regions") == region &&
		job.string("jobName") == "OpenService_system" && job.string("pluginType") == "saltstack" &&
		job.string("opsId") == "" && job.string("groupId") == "" && job.string("parentId") == "" &&
		job.string("environmentId") == ""
}

// historicalCSBDeploymentJob observes only an already imported original job.
// An unproven or competing link is left pending. This never dispatches a job
// or generates a new subscription report.
func historicalCSBDeploymentJob(ctx context.Context, tx *sql.Tx, app string, order, step document) (document, error) {
	jobID := step.string(historicalCSBDeployCandidate)
	if !validHistoricalEC2ID(jobID) || !validHistoricalEC2ID(order.string("id")) || !validHistoricalEC2ID(step.string("taskId")) {
		return nil, nil
	}
	var computeReceipt sql.NullString
	var uniqueDeployment, competing bool
	err := tx.QueryRowContext(ctx, `SELECT
		(SELECT CASE WHEN count(*)=1 AND coalesce(bool_and(payload->>'esImportSourceApp'=$4),false)
		 THEN min(payload->>'csbOrderReceipt') END
		 FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
		 AND payload->>'opsId'=$3 AND payload->>'taskType'='createEC2'),
		(SELECT count(*)=1 AND coalesce(bool_and(id=$5 AND payload->>$6::text=$7),false)
		 FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
		 AND payload->>'opsId'=$3 AND payload->>'taskType'='deployApp'),
		EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND id<>$5
		 AND payload->>'taskType'='deployApp'
		 AND (payload->>$6::text=$7 OR (payload->>'esImportReceiptFamily'=$8 AND payload->>'esImportReceiptID'=$7)
		 OR payload->'execResult'->>'jobId'=$7))`,
		resourceTaskFamily, app, order.string("id"), order.string("esImportSourceApp"), step.string("taskId"),
		historicalCSBDeployCandidate, jobID, modelJobFamily).Scan(&computeReceipt, &uniqueDeployment, &competing)
	if err != nil || !validHistoricalEC2ID(computeReceipt.String) || !uniqueDeployment || competing {
		return nil, err
	}
	// findDocument fills the public jobId from the row key. Preserve the
	// stored original identity here so a contradictory payload fails closed.
	var raw []byte
	err = tx.QueryRowContext(ctx, "SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3",
		modelJobFamily, jobID, app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var job document
	if json.Unmarshal(raw, &job) != nil || !csbDeploymentHistoryMatches(app, order, step, job) {
		return nil, nil
	}
	return job, nil
}

func withoutCSBDeploymentImportReference(step document) document {
	delete(step, historicalCSBDeployCandidate)
	return step
}
