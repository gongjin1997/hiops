package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type historicalDialingAttempt struct {
	document               portalInput
	count, limit, interval int64
}

func oldDialingAttempt(h engineeringHistory, observed legacyEngineeringStatus, awaitingScript bool) *historicalDialingAttempt {
	if h.stage != "test" || observed.state != "fail" && (observed.state != "success" || awaitingScript) {
		return nil
	}
	var document portalInput
	if json.Unmarshal([]byte(h.result), &document) != nil {
		return nil
	}
	limit := engineeringInt(document["retryMaxTime"])
	count := engineeringInt(document["retryTime"])
	interval := max(int64(1), engineeringInt(document["retryIntervalTime"]))
	if limit < 1 || count < 0 || count >= limit || limit > 604800/interval {
		return nil
	}
	count++
	document["retryTime"] = count
	return &historicalDialingAttempt{document: document, count: count, limit: limit, interval: interval}
}

func (s *Server) retryImportedDialing(ctx context.Context, tx *sql.Tx, h engineeringHistory, id, actor string, old *historicalDialingAttempt) (string, error) {
	var level string
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(deploy_level,'') FROM legacy_deploy_service_log WHERE id=$1", id).Scan(&level); err != nil {
		return "", err
	}
	old.document["call"] = portalInput{}
	old.document["loopBeginTime"] = time.Now().UnixMilli()
	old.document["status"], old.document["message"] = "create", "拨测结果失败，等待下一次检查"
	if _, err := tx.ExecContext(ctx, "UPDATE legacy_deploy_service_log SET status='create',dialing_test=$2 WHERE id=$1", id, marshalEngineering(old.document)); err != nil {
		return "", err
	}
	receipt := portalInput{"attempt": old.count, "historicalTestMax": old.limit, "historicalTestInterval": old.interval}
	_, err := s.queueEngineeringTx(ctx, tx, engineeringRunInput{
		project: h.project, stage: "test", level: level, kind: "single", services: []string{id},
		imported: &h, receipt: receipt, retryAfter: old.interval,
	}, actor)
	if err != nil {
		return "", err
	}
	return readEngineeringServiceStage(ctx, tx, id, h.stage)
}
