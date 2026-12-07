package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const SubscribePrefix = ServicePrefix + "/subscribe"
const subscribeConfigFamily = "dp_subscribe_config"
const subscriptionFamily = "dp_subcribe_data"

func (s service) registerSubscriptions(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+OrderPath, s.subscriptionAccess("subscribe", access, s.handle(s.receiveSubscription)))
	mux.Handle("POST "+SubscribePrefix+"/config/list", access(s.handle(s.subscriptionConfigList)))
	mux.Handle("POST "+SubscribePrefix+"/config/save", access(s.handle(s.saveSubscriptionConfig)))
	mux.Handle("DELETE "+SubscribePrefix+"/config/delete/{id}", access(s.handle(s.deleteSubscriptionConfig)))
	mux.Handle("POST "+SubscribePrefix+"/list", access(s.handle(s.subscriptionList)))
	mux.Handle("POST "+SubscribePrefix+"/updateStatus/{id}/{status}", access(s.handle(s.updateSubscriptionStatus)))
}

func (s service) subscriptionConfigList(r *http.Request, in document) (reply, error) {
	return s.pageSubscriptions(r, in, subscribeConfigFamily, []string{"service", "serviceName", "projectId", "subscribeType", "pkg"})
}

func (s service) subscriptionList(r *http.Request, in document) (reply, error) {
	return s.pageSubscriptions(r, in, subscriptionFamily, []string{"service", "subscriptionId", "subSubscriptionId", "projectId", "subscribeType", "pluginType", "status"})
}

func (s service) pageSubscriptions(r *http.Request, in document, family string, fields []string) (reply, error) {
	page, size, err := listDefaults(in)
	if err != nil {
		return reply{}, err
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	where := ` FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND ($3='' OR id=$3)`
	args := []any{family, appID(r), in.string("id")}
	for _, field := range fields {
		if value := in.string(field); value != "" {
			args = append(args, value)
			where += " AND payload->>'" + field + "'=$" + strconv.Itoa(len(args))
		}
	}
	var total int
	if err = tx.QueryRowContext(ctx, "SELECT count(*)"+where, args...).Scan(&total); err != nil {
		return reply{}, err
	}
	pages := " LIMIT $" + strconv.Itoa(len(args)+1) + " OFFSET $" + strconv.Itoa(len(args)+2)
	rows, err := tx.QueryContext(ctx, "SELECT id,payload"+where+" ORDER BY id DESC"+pages, append(args, size, (page-1)*size)...)
	if err != nil {
		return reply{}, err
	}
	data, err := readDocuments(rows, "id")
	if err != nil {
		return reply{}, err
	}
	for _, row := range data {
		delete(row, "appId")
		for _, field := range []string{"reportKey", "reportAttempt", "reportAttemptAt", "reportStatus", "reportDetails", "reportActor", "reportedKey"} {
			delete(row, field)
		}
		delete(row, "requestDigest")
		if attributes, ok := row["attributes"].(map[string]any); ok {
			delete(attributes, "security_code")
			delete(attributes, "securityCode")
			delete(attributes, "private_attrs")
			delete(attributes, "privateAttrs")
		}
	}
	return reply{Code: "200", Data: data, Total: &total, Message: "查询成功"}, tx.Commit()
}

func (s service) saveSubscriptionConfig(r *http.Request, in document) (reply, error) {
	if err := subscriptionConfigFields(in); err != nil {
		return reply{}, err
	}
	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	id, app, actor := in.string("id"), appID(r), r.Header.Get("userid")
	now := time.Now().Format(timeFormat)
	entry := document{"appId": app}
	if id != "" {
		entry, err = findDocument(ctx, tx, subscribeConfigFamily, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("修改配置记录不存在")
		}
		if err != nil {
			return reply{}, err
		}
		entry["updateBy"], entry["updateTime"] = actor, now
	} else {
		id = uuid()
		entry["id"], entry["createBy"], entry["createTime"] = id, actor, now
	}
	for _, key := range []string{"service", "serviceName", "projectId", "amId", "groupId", "pkg", "params", "mapping", "baseData"} {
		entry[key] = in[key]
	}
	entry["subscribeType"] = nil
	if kind := in.string("subscribeType"); kind != "" {
		entry["subscribeType"], _ = strconv.Atoi(kind)
	}
	for _, ref := range []struct{ field, family, idKey string }{{"amId", modelFamily, "amId"}, {"groupId", modelGroupFamily, "id"}} {
		if target := in.string(ref.field); target != "" {
			if _, err = findDocument(ctx, tx, ref.family, target, ref.idKey, app, ref.family == modelFamily); errors.Is(err, sql.ErrNoRows) {
				return reply{}, modelError("配置引用的模板或运行组不存在或不可访问")
			} else if err != nil {
				return reply{}, err
			}
		}
	}
	if err = checkConfigDuplicate(ctx, tx, app, id, in); err != nil {
		return reply{}, err
	}
	if err = saveDocument(ctx, tx, subscribeConfigFamily, id, entry); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "subscription.config.save", id)
	return reply{Code: "200", Message: "保存成功"}, nil
}

func subscriptionConfigFields(in document) error {
	for _, key := range []string{"service", "serviceName", "projectId"} {
		value, ok := in[key].(string)
		if !ok || strings.TrimSpace(value) == "" || len(value) > 255 {
			return modelError("订购配置字段 " + key + " 无效")
		}
	}
	kind := in.string("subscribeType")
	if kind != "" && kind != "1" && kind != "2" {
		return modelError("订购类型错误")
	}
	if in["params"] != nil {
		rules, ok := in["params"].([]any)
		if !ok || len(rules) > 1000 {
			return modelError("订购参数规则无效")
		}
		for _, rule := range in.objects("params") {
			if strings.TrimSpace(rule.string("key")) == "" {
				return modelError("订购参数规则缺少参数键")
			}
		}
	}
	return nil
}

func checkConfigDuplicate(ctx context.Context, tx *sql.Tx, app, id string, in document) error {
	var duplicate bool
	err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1
 AND payload->>'appId'=$2 AND id<>$3 AND payload->>'service'=$4
 AND coalesce(payload->>'subscribeType','')=$5
 AND ($5='' OR coalesce(payload->>'pkg','')=$6))`, subscribeConfigFamily, app, id, in.string("service"), in.string("subscribeType"), in.string("pkg")).Scan(&duplicate)
	if err == nil && duplicate {
		return modelError("新增配置已存在")
	}
	return err
}

func (s service) deleteSubscriptionConfig(r *http.Request, _ document) (reply, error) {
	id := r.PathValue("id")
	result, err := s.db.ExecContext(r.Context(), `DELETE FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, subscribeConfigFamily, id, appID(r))
	if err != nil {
		return reply{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return reply{}, err
	}
	if n == 0 {
		return reply{}, modelError("删除对象不存在")
	}
	s.record(r, "subscription.config.delete", id)
	return reply{Code: "200", Message: "删除成功"}, nil
}

func (s service) updateSubscriptionStatus(r *http.Request, _ document) (reply, error) {
	return s.publishSubscriptionStatus(r, r.PathValue("id"), r.PathValue("status"), "手工上报")
}

func (s service) publishSubscriptionStatus(r *http.Request, id, status, details string) (reply, error) {
	if status != "1" && status != "2" {
		return reply{}, modelError("状态值错误")
	}
	if !s.hasSubscriptionReport() {
		return reply{}, modelError("未配置订购结果回传提供方")
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	record, err := findDocument(ctx, tx, subscriptionFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("订购记录不存在")
	}
	if err != nil {
		return reply{}, err
	}
	attributes, _ := record["attributes"].(map[string]any)
	if attributes == nil {
		return reply{}, modelError("订购记录缺少属性")
	}
	order := document(attributes).string("subscription_id")
	if order == "" {
		order = document(attributes).string("subscriptionId")
	}
	if !validCloudComputeID(order) || order == "." || order == ".." {
		return reply{}, modelError("订购记录缺少有效标识")
	}
	// Bind repeat deliveries to the very same status request. A provider may
	// deduplicate on the header if its first response was lost.
	key := "subscription-result-" + id + "-" + status
	if record.string("reportedKey") == key {
		return reply{Code: "200", Message: "修改成功"}, nil
	}
	if record.string("reportKey") != "" && record.string("reportKey") != key {
		return reply{}, modelError("上次回传结果仍待确认")
	}
	if held, parseErr := time.Parse(time.RFC3339Nano, record.string("reportAttemptAt")); parseErr == nil &&
		record.string("reportAttempt") != "" && time.Since(held) < 45*time.Second {
		return reply{}, modelError("当前订购结果正在回传")
	}
	actor := r.Header.Get("userid")
	if stored := record.string("reportStatus"); stored != "" {
		if stored != status || record.string("reportActor") == "" {
			return reply{}, modelError("回传结果与已登记的请求不一致")
		}
		details, actor = record.string("reportDetails"), record.string("reportActor")
	}
	attempt := uuid()
	record["reportStatus"], record["reportDetails"], record["reportActor"] = status, details, actor
	record["reportKey"], record["reportAttempt"], record["reportAttemptAt"] = key, attempt, time.Now().UTC().Format(time.RFC3339Nano)
	if err = saveDocument(ctx, tx, subscriptionFamily, id, record); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	statusNum, _ := strconv.Atoi(status)
	attributes["details"], attributes["status"] = details, statusNum
	if status == "2" {
		delete(attributes, "resource_hrns")
		delete(attributes, "resourceHrns")
	}
	delete(attributes, "private_attrs")
	delete(attributes, "privateAttrs")
	delete(attributes, "security_code")
	delete(attributes, "securityCode")
	body := document{"data": []document{{"type": record["type"], "attributes": attributes}}}
	if s.hasOriginalSubscriptionReport() {
		err = s.reportOriginalSubscription(ctx, app, order, key, document(attributes), body)
	} else {
		_, err = s.provider.postSubscriptionResult(ctx, s.provider.report.JoinPath(order, "result"), key, app, actor, body)
	}
	if err != nil {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		defer cancel()
		_, _ = s.db.ExecContext(release, "UPDATE liveops_deployment_doc SET payload=payload-'reportAttempt'-'reportAttemptAt'"+
			" WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'reportAttempt'=$4",
			subscriptionFamily, id, app, attempt)
		return reply{}, err
	}
	next := "success"
	if status == "2" {
		next = "fail"
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	now := time.Now().Format(timeFormat)
	result, err := s.db.ExecContext(persist, `UPDATE liveops_deployment_doc SET payload=(payload-'reportKey'-'reportAttempt'-'reportAttemptAt'-'reportStatus'-'reportDetails'-'reportActor') ||
 jsonb_build_object('reportedKey',$4::text,'status',$5::text,'updateTime',$6::text) WHERE family=$1 AND id=$2
 AND payload->>'appId'=$3 AND payload->>'reportKey'=$4 AND payload->>'reportAttempt'=$7`, subscriptionFamily, id, app, key, next, now, attempt)
	if err != nil {
		return reply{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return reply{}, err
	}
	if n == 0 {
		var confirmed bool
		if err := s.db.QueryRowContext(persist, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'reportedKey'=$4)`, subscriptionFamily, id, app, key).Scan(&confirmed); err != nil {
			return reply{}, err
		}
		if !confirmed {
			return reply{}, modelError("回传租约已变更，结果待确认")
		}
	} else {
		s.record(r, "subscription.report", id+" "+next)
	}
	return reply{Code: "200", Message: "修改成功"}, nil
}
