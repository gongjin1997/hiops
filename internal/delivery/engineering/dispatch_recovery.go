package engineering

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/httpx"
)

func (s *Service) reconcileEngineeringDispatch(ctx context.Context, tx *sql.Tx, i engineeringItem) (bool, error) {
	err := s.reconcileEngineeringDispatchResult(ctx, tx, i)
	return err == nil, err
}

func (s *Service) reconcileEngineeringDispatchResult(ctx context.Context, tx *sql.Tx, i engineeringItem) error {
	receipt := i.receipt
	if receipt == nil {
		receipt = httpx.PortalInput{}
	}
	if httpx.PortalText(receipt, "provider") == "service_check" {
		if jobs, ok := receipt["nodeJobs"].([]any); ok && len(jobs) > 0 {
			if err := s.scheduleEngineeringWatch(ctx, tx, i, receipt, "等待节点侧服务检查完成"); err != nil {
				return err
			}
			return tx.Commit()
		}
	}
	_, err := s.markEngineeringUnconfirmed(ctx, tx, i, "提交结果待核对，未重复发起")
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}
