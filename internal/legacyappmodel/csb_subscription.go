package legacyappmodel

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"time"

	"liveops/internal/legacyobject"
)

const csbSubscriptionScope = "csb-order"
const csbReportKind = "reportSubResult"

type csbReportRegistration struct {
	Endpoint          string `json:"endpoint,omitempty"`
	AppID             string `json:"appId,omitempty"`
	TokenKey          string `json:"tokenKey"`
	ReportKey         string `json:"reportKey"`
	AccountID         string `json:"accountId"`
	IdempotentRetries bool   `json:"idempotentRetries,omitempty"`
}
type csbReportTarget struct {
	binding, site, appID, accountID, key string
	cloud                                *CloudRuntime
	idempotentRetries                    bool
}

func csbReportTargets(environment string, connection csbOrderConnection, computeSite string) (map[string]*csbReportTarget, error) {
	if len(connection.Reports) == 0 {
		return nil, nil
	}
	const invalid = modelError("CSB 订购方回报登记无效")
	if len(connection.Reports) > 128 {
		return nil, invalid
	}
	out := make(map[string]*csbReportTarget, len(connection.Reports))
	for service, cfg := range connection.Reports {
		if cfg.Endpoint == "" {
			cfg.Endpoint = connection.Endpoint
		}
		if cfg.AppID == "" {
			cfg.AppID = connection.ProviderApp
		}
		address, err := url.Parse(cfg.Endpoint)
		if err != nil || address.Scheme != "https" || address.Hostname() == "" || address.User != nil || address.Fragment != "" || address.RawQuery != "" || address.ForceQuery || address.Opaque != "" ||
			!validHistoricalEC2ID(service) || !validHistoricalEC2ID(cfg.AppID) || !validHistoricalEC2ID(cfg.AccountID) || !validCSBHeader(cfg.TokenKey) || !validCSBHeader(cfg.ReportKey) || cfg.TokenKey == cfg.ReportKey {
			return nil, invalid
		}
		site := csbSite(address)
		if site == computeSite && (cfg.ReportKey == connection.SaveKey || cfg.ReportKey == connection.ExecuteKey || cfg.ReportKey == connection.DetailKey ||
			cfg.TokenKey == connection.SaveKey || cfg.TokenKey == connection.ExecuteKey || cfg.TokenKey == connection.DetailKey) {
			return nil, invalid
		}
		p, err := WithCloudRuntime(nil, cfg.Endpoint, cfg.TokenKey)
		if err != nil {
			return nil, invalid
		}
		bind := resourceNetworkID("csb-terminal-report-v1", environment, service, site, cfg.AppID, cfg.AccountID, cfg.TokenKey, cfg.ReportKey)
		out[service] = &csbReportTarget{binding: bind, site: site, appID: cfg.AppID, accountID: cfg.AccountID, key: cfg.ReportKey, cloud: p.cloudRuntime, idempotentRetries: cfg.IdempotentRetries}
	}
	return out, nil
}

type csbSubscription struct {
	Target              *csbReportTarget
	Service, Root, Leaf string
	Envelope            document
}

func csbSubscriptionInput(r *http.Request, in document, reader *CSBOrderReader) (document, *csbSubscription, error) {
	b, issuer := r.Context().Value(subscriptionIdentityKey{}).(subscriptionIngressBinding)
	raw, has := in["subscription"]
	if !has && !issuer {
		return in, nil, nil
	}
	if !issuer || b.Scope != csbSubscriptionScope || !has || b.Actor != r.Header.Get("userid") || b.AppID != appID(r) ||
		reader == nil || reader.reports[b.Service] == nil {
		return nil, nil, modelError("订购引用需要本环境已登记的订购服务身份和回报连接")
	}
	entry, ok := raw.(map[string]any)
	if !ok {
		return nil, nil, modelError("订购数据须为对象")
	}
	sub, err := parseCSBSubscription(entry)
	if err != nil {
		return nil, nil, err
	}
	sub.Service, sub.Target = b.Service, reader.reports[b.Service]
	if provided, ok := in["service"]; ok && provided != b.Service {
		return nil, nil, modelError("订购服务与登记身份不一致")
	}
	spec := maps.Clone(in)
	delete(spec, "subscription")
	delete(spec, "service")
	return spec, sub, nil
}

func parseCSBSubscription(original document) (*csbSubscription, error) {
	const invalid = modelError("订购服务须提供有效的主订购号、子订购号和资源信息")
	raw, err := json.Marshal(original)
	if err != nil || len(raw) > 128<<10 {
		return nil, invalid
	}
	input, err := decodeESImportObject(raw)
	if err != nil || !validHistoricalEC2ID(input.string("type")) {
		return nil, invalid
	}
	attrs := objectField(input, "attributes")
	if attrs == nil {
		return nil, invalid
	}
	aliases := func(a, b string) (string, bool) {
		x, xok := attrs[a].(string)
		y, yok := attrs[b].(string)
		if attrs[a] != nil && !xok || attrs[b] != nil && !yok || xok && yok && x != y {
			return "", false
		}
		if !xok {
			x = y
		}
		return x, validHistoricalEC2ID(x)
	}
	root, ok1 := aliases("subscription_id", "subId")
	leaf, ok2 := aliases("sub_subscription_id", "childSubId")
	if !ok1 || !ok2 {
		return nil, invalid
	}
	resources, has := attrs["resource_hrns"]
	originalResources, old := attrs["resourceHrns"]
	if has && old {
		return nil, invalid
	}
	if old {
		resources = originalResources
		has = true
	}
	delete(attrs, "subId")
	delete(attrs, "childSubId")
	delete(attrs, "resourceHrns")
	attrs["subscription_id"], attrs["sub_subscription_id"] = root, leaf
	if has {
		rows, ok := resources.([]any)
		if !ok || len(rows) > 100 {
			return nil, invalid
		}
		for _, v := range rows {
			row, ok := v.(map[string]any)
			if !ok || row == nil {
				return nil, invalid
			}
		}
		attrs["resource_hrns"] = rows
	}
	// The sender submits a new order. Only durable local work determines
	// outcome, resource IDs, display names and timestamps in its result.
	delete(attrs, "status")
	delete(attrs, "details")
	return &csbSubscription{Root: root, Leaf: leaf, Envelope: input}, nil
}

func (s service) csbSubscriptionTag(orderTag string, sub *csbSubscription) string {
	if sub == nil {
		return orderTag
	}
	raw, _ := json.Marshal(sub.Envelope)
	h := hmac.New(sha256.New, []byte(s.credentialKey))
	fmt.Fprintf(h, "%s\x00%s\x00", orderTag, sub.Service)
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}

func csbReportNumber(sub *csbSubscription) string {
	// The receiver's child subscription is the unique result subject, even
	// when separate local services or environments use the same destination.
	return resourceNetworkID("csb-subscriber-child-v1", sub.Target.site, sub.Target.appID, sub.Leaf)
}

func (s service) csbReportSealOwner(app, id, service, purpose string) string {
	return resourceNetworkID("csb-subscription-seal-v1", s.parameterEnvironment, app, id, service, purpose)
}

func (s service) sealCSBReport(app, id, service, purpose string, raw []byte) (string, error) {
	sealed, err := legacyobject.SealCredential(s.credentialKey, s.csbReportSealOwner(app, id, service, purpose), string(raw))
	if err != nil {
		return "", modelError("订购回报的环境凭据密钥不可用")
	}
	return base64.StdEncoding.EncodeToString(sealed), nil
}

func (s service) openCSBReport(app, id, service, purpose, field string) ([]byte, error) {
	sealed, err := base64.StdEncoding.DecodeString(field)
	if err != nil {
		return nil, modelError("订购回报快照与原订单不一致")
	}
	clear, err := legacyobject.OpenCredential(s.credentialKey, s.csbReportSealOwner(app, id, service, purpose), sealed)
	if err != nil {
		return nil, modelError("订购回报快照与原订单不一致")
	}
	return []byte(clear), nil
}

func (s service) csbReportAccount(ctx context.Context, tx *sql.Tx, app string, target *csbReportTarget) (document, error) {
	account, err := findDocument(ctx, tx, cloudAccountFamily, target.accountID, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, modelError("本环境缺少订购方回报账号")
	}
	if err != nil {
		return nil, err
	}
	if account.string("project") != target.appID || pendingCloudAccountAuthorization(account) || account.string("account") == "" ||
		account.string("credentialMode") != "manual" || account.string("useCommission") != "false" {
		return nil, modelError("订购方账号与外部应用或凭据类型不一致")
	}
	return account, nil
}

func (s service) attachCSBSubscription(ctx context.Context, tx *sql.Tx, app string, order document, sub *csbSubscription) error {
	if sub == nil {
		return nil
	}
	account, err := s.csbReportAccount(ctx, tx, app, sub.Target)
	if err != nil {
		return err
	}
	id := order.string("id")
	taskID := resourceNetworkID("csb-report-task-v1", id)
	key := csbReportNumber(sub)
	owner := s.csbOwner(app, id, taskID)
	row, err := tx.ExecContext(ctx, `INSERT INTO liveops_elb_resource_owner(resource_key,owner_key) VALUES($1,$2)
ON CONFLICT(resource_key) DO UPDATE SET owner_key=EXCLUDED.owner_key WHERE liveops_elb_resource_owner.owner_key=EXCLUDED.owner_key`, key, owner)
	if err != nil {
		return err
	}
	n, err := row.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return modelError("该订购方的子订购号已绑定其他订单")
	}
	raw, err := json.Marshal(sub.Envelope)
	if err != nil {
		return err
	}
	sealed, err := s.sealCSBReport(app, id, sub.Service, "subscription", raw)
	if err != nil {
		return err
	}
	stamp := order.string("createTime")
	reader := s.provider.csbReader()
	step := document{"appId": app, "taskId": taskID, "opsId": id, "createBy": order["createBy"], "createTime": stamp, "taskName": "回报订购方", "taskType": csbReportKind, "orderBy": 3,
		"status": "create", "providerStatus": "waiting", "execBody": document{"subscription": sealed, "binding": sub.Target.binding, "key": key, "accountScope": csbReportAccountScope(account),
			"computeScope": order["csbScope"], "computeSite": resourceNetworkID(reader.site, reader.connection.ProviderApp)}}
	if order.string("executor") == csbAppExecutor {
		step["orderBy"] = 4
	}
	order["csbReportTaskId"], order["subscriptionReportStatus"], order["subscriptionService"] = taskID, "waiting", sub.Service
	return saveDocument(ctx, tx, resourceTaskFamily, taskID, step)
}

func csbReportAccountScope(account document) string {
	return resourceNetworkID("csb-report-account-v1", account.string("id"), account.string("appId"), account.string("project"), account.string("enterprise"), account.string("account"))
}

func buildCSBReportBody(subscription *csbSubscription, order document, success bool, stamp time.Time) ([]byte, error) {
	// parseCSBSubscription has already decoded a fresh private snapshot.
	attrs := objectField(subscription.Envelope, "attributes")
	status, details := "1", ""
	if !success {
		status, details = "2", "liveops deploy fail!"
	}
	attrs["status"], attrs["details"] = status, details
	if rows, ok := attrs["resource_hrns"].([]any); ok {
		for _, v := range rows {
			row := v.(map[string]any)
			row["time"], row["name"], row["resource_id"] = stamp.UnixMilli(), order.string("stackName"), order.string("id")
		}
	}
	return json.Marshal(document{"data": []document{subscription.Envelope}})
}
