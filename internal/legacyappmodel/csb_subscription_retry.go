package legacyappmodel

import (
	"context"
	"database/sql"
	"net/http"
)

const CSBReportRetryPath = CSBOrderPath + "/{order}/report/retry"

func (s service) mayRetryCSBReport(ctx context.Context, tx *sql.Tx, app, actor string, order document, stable bool) (bool, error) {
	reader := s.provider.csbReader()
	if reader == nil || reader.reports[order.string("subscriptionService")] == nil || csbReportOutcome(order) == "" {
		return false, nil
	}
	target := reader.reports[order.string("subscriptionService")]
	state := order.string("subscriptionReportStatus")
	if state != "rejected" && !(state == "unconfirmed" && target.idempotentRetries) {
		return false, nil
	}
	frozenOrder, _, _, err := s.csbReportPair(ctx, tx, app, order.string("id"))
	if err != nil || frozenOrder == nil {
		return false, err
	}
	ok, err := s.csbReportController(ctx, tx, actor, order.string("id"), stable)
	if err != nil || !ok {
		return false, err
	}
	return s.csbReportPermitted(ctx, tx, app, order, stable)
}

func (s service) csbReportController(ctx context.Context, tx *sql.Tx, actor, id string, stable bool) (bool, error) {
	for _, action := range []string{CSBOrderPath, ResourceStackPrefix + "/modifyStatckStatus", CSBOrderPath + "/" + id + "/report/retry"} {
		ok, err := s.canDeployStack(ctx, tx, actor, action, stable)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

func (s service) retryCSBReport(r *http.Request, _ document) (reply, error) {
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	id := r.PathValue("order")
	if !validHistoricalEC2ID(id) {
		return reply{}, modelError("订购回报订单号无效")
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	order, step, target, err := s.csbReportPair(ctx, tx, app, id)
	if err != nil {
		return reply{}, err
	}
	if order == nil || csbReportOutcome(order) == "" {
		return reply{}, modelError("当前环境没有可重试的订单回报")
	}
	ok, err := s.csbReportController(ctx, tx, actor, id, true)
	if err != nil {
		return reply{}, err
	}
	if !ok {
		return reply{}, modelError("当前账号没有本环境订单控制权限")
	}
	ok, err = s.csbReportPermitted(ctx, tx, app, order, true)
	if err != nil {
		return reply{}, err
	}
	if !ok {
		return reply{}, modelError("原订购服务或执行人尚未恢复授权")
	}
	switch order.string("subscriptionReportStatus") {
	case "queued", "sending", "confirmed":
		return reply{Code: "200"}, tx.Commit()
	case "unconfirmed":
		if !target.idempotentRetries {
			return reply{}, modelError("订购方确认结果未知，当前登记未声明支持幂等回报重试")
		}
	case "rejected":
	default:
		return reply{}, modelError("当前订单回报无需重试")
	}
	body := objectField(step, "execBody")
	if body.string("payload") == "" || body.string("deliveryKey") == "" {
		return reply{}, modelError("缺少原回报凭据")
	}
	order["subscriptionReportStatus"] = "queued"
	delete(order, "workerCheckedAt")
	step["status"], step["providerStatus"], step["retryBy"] = "create", "queued", actor
	delete(step, "endDate")
	if err = saveCSBOrder(ctx, tx, order, step); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "resource.stack.csb.retry-subscription-report", id)
	return reply{Code: "200"}, nil
}
