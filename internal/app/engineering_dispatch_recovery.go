package app

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"net/url"
)

func (s *Server) storeEngineeringDispatchBaseline(ctx context.Context, i engineeringItem, receipt portalInput) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	updated, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`engineering_items SET receipt=$3
 WHERE run_id=$1 AND service=$2 AND state='dispatch'`, i.run, i.service, marshalEngineering(receipt))
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return policyError("部署已不处于提交阶段")
	}
	if err = writeEngineeringLog(ctx, tx, i.service, "deploy", "run", "正在提交已登记模板", i.actor, receipt); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) reconcileEngineeringDispatch(ctx context.Context, tx *sql.Tx, i engineeringItem) (bool, error) {
	err := s.reconcileEngineeringDispatchResult(ctx, tx, i)
	return err == nil, err
}

func (s *Server) reconcileEngineeringDispatchResult(ctx context.Context, tx *sql.Tx, i engineeringItem) error {
	receipt := i.receipt
	if receipt == nil {
		receipt = portalInput{}
	}
	if portalText(receipt, "provider") == "service_check" {
		if jobs, ok := receipt["nodeJobs"].([]any); ok && len(jobs) > 0 {
			if err := s.scheduleEngineeringWatch(ctx, tx, i, receipt, "等待节点侧服务检查完成"); err != nil {
				return err
			}
			return tx.Commit()
		}
	}
	if s.options.IaCProvider != nil && portalText(receipt, "provider") == "iac" {
		id, reqID := portalText(receipt, "priorStackId"), portalText(receipt, "requestId")
		if validReleaseText(id, 256) && reqID != "" {
			remote, err := s.options.IaCProvider.Do(ctx, "GET", "/rest/v1/stack/eaas/info", url.Values{"id": {id}, "detail": {"true"}}, nil)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			row := mapField(remote, "data")
			if err == nil && acceptedEngineeringResponse(remote) && historicalText(row, "id", "stackId") == id &&
				historicalText(row, "requestId", "request_id") == reqID && engineeringInt(row["updateTime"]) > engineeringInt(receipt["previousUpdate"]) {
				receipt["stackId"] = id
				if err = s.scheduleEngineeringWatch(ctx, tx, i, receipt, "已按资源栈和请求标识核对提交回执"); err != nil {
					return err
				}
				return tx.Commit()
			}
		}
	}
	receipt["unconfirmed"] = true
	if err := s.completeEngineering(ctx, tx, i, "fail", "提供方提交结果待核对，未重复发起", receipt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	return tx.Commit()
}
