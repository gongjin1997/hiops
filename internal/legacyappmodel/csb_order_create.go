package legacyappmodel

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"liveops/internal/legacyobject"
)

// The released V1 consumer received an existing order ID. This native route
// creates the local order and its durable handoff atomically.
const CSBOrderPath = "/liveops/api/v1/resource-orders/csb"
const nativeCSBExecutor = "csb-order"
const csbSaveQueued = "csb-save-queued"
const csbSaveSending = "csb-save-sending"
const csbExecuteQueued = "csb-execute-queued"
const csbExecuteSending = "csb-execute-sending"
const csbSaveUnknown = "csb-save-unconfirmed"
const csbExecuteUnknown = "csb-execute-unconfirmed"
const csbReceiptConflict = "csb-receipt-conflict"

type csbOrderSpec struct {
	OrderID      string
	Template     string
	Version      string
	Number       string
	Alias        string
	Password     string
	Timeout      string
	DeployApp    string `json:"deployAppId,omitempty"`
	DeployConfig string `json:"deployConfId,omitempty"`
}

func csbText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= max && strings.IndexFunc(value, unicode.IsControl) == -1
}

func readCSBOrderSpec(in document) (csbOrderSpec, error) {
	var spec csbOrderSpec
	for k := range in {
		switch k {
		case "orderId", "template", "version", "macNum", "macAliasName", "rootPwd", "timeOut", "deployAppId", "deployConfId":
		default:
			return spec, modelError("CSB 订单含不支持的参数")
		}
	}
	// The original DTO sent the count as text. An integral JSON number from a
	// native client is normalized to the same wire value and request identity.
	spec = csbOrderSpec{OrderID: in.string("orderId"), Template: in.string("template"), Version: in.string("version"),
		Number: in.string("macNum"), Alias: in.string("macAliasName"), Timeout: in.string("timeOut")}
	for _, key := range []string{"orderId", "template", "version", "macAliasName"} {
		if _, ok := in[key].(string); !ok {
			return spec, modelError("请填写订单号、模板、版本和主机别名")
		}
	}
	if supplied, exists := in["rootPwd"]; exists {
		password, ok := supplied.(string)
		if !ok || (password != "" && !csbText(password, 4096)) {
			return spec, modelError("云主机凭据格式无效")
		}
		spec.Password = password
	}
	model, hasModel := in["deployAppId"]
	label, hasLabel := in["deployConfId"]
	if hasModel || hasLabel {
		var okModel, okLabel bool
		spec.DeployApp, okModel = model.(string)
		spec.DeployConfig, okLabel = label.(string)
		if !okModel || !okLabel || !validHistoricalEC2ID(spec.DeployApp) || !validHistoricalEC2ID(spec.DeployConfig) {
			return spec, modelError("请同时选择有效的部署应用模板和配置标签")
		}
	}
	count, err := strconv.Atoi(spec.Number)
	if err != nil || count < 1 || count > 100 || !validHistoricalEC2ID(spec.OrderID) ||
		!csbText(spec.Template, 512) || !csbText(spec.Version, 128) || !csbText(spec.Alias, 255) {
		return spec, modelError("订单号、模板、版本、主机别名或主机数量无效")
	}
	spec.Number = strconv.Itoa(count)
	if spec.Timeout == "" {
		spec.Timeout = "180"
	}
	ticks, err := strconv.Atoi(spec.Timeout)
	if err != nil || ticks < 1 || ticks > 8640 {
		return spec, modelError("CSB 订单超时范围为 1 至 8640 个十秒单位")
	}
	spec.Timeout = strconv.Itoa(ticks)
	return spec, nil
}

func (s service) csbCredentialOwner(app, id string) string {
	return strings.Join([]string{"csb-order-v1", s.parameterEnvironment, app, id}, "\x00")
}

func (s service) csbRequestTag(owner string, spec csbOrderSpec) string {
	// Public reads must not offer an offline password verifier. Secret-bearing
	// request identities stay inside the private task body and are keyed.
	raw, _ := json.Marshal(spec)
	mac := hmac.New(sha256.New, []byte(s.credentialKey))
	mac.Write([]byte(owner))
	mac.Write([]byte{0})
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s service) createCSBOrder(r *http.Request, in document) (reply, error) {
	reader := s.provider.csbReader()
	orderInput, subscription, err := csbSubscriptionInput(r, in, reader)
	if err != nil {
		return reply{}, err
	}
	spec, err := readCSBOrderSpec(orderInput)
	if err != nil {
		return reply{}, err
	}
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	if reader == nil || reader.writeScope == "" || s.parameterEnvironment == "" || app == "" {
		return reply{}, modelError("当前环境尚未登记 CSB 订单保存和执行操作")
	}
	id := resourceNetworkID("csb-order-v1", s.parameterEnvironment, app, spec.OrderID)
	taskID := resourceNetworkID("csb-create-ec2-v1", id)
	owner := s.csbCredentialOwner(app, id)
	tag := s.csbSubscriptionTag(s.csbRequestTag(owner, spec), subscription)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	allowed, err := s.canDeployStack(ctx, tx, actor, CSBOrderPath, true)
	if err != nil {
		return reply{}, err
	}
	if !allowed {
		return reply{}, modelError("当前账号没有本环境资源开通权限")
	}
	answer := reply{Code: "200", Fields: document{"stackId": id}}
	old, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if err == nil {
		task, err := findDocument(ctx, tx, resourceTaskFamily, taskID, "taskId", app, false)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return reply{}, err
		}
		body := objectField(task, "execBody")
		if !isNativeCSB(old.string("executor")) || old.string("createBy") != actor ||
			old.string("csbTaskId") != taskID || task.string("opsId") != id || task.string("taskType") != "createEC2" ||
			!hmac.Equal([]byte(body.string("requestTag")), []byte(tag)) {
			return reply{}, modelError("订单号已用于其他 CSB 请求")
		}
		return answer, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return reply{}, err
	}
	if spec.Password == "" {
		var unique [24]byte
		if _, err := rand.Read(unique[:]); err != nil {
			return reply{}, err
		}
		spec.Password = "Lo9!" + base64.RawURLEncoding.EncodeToString(unique[:])
	}
	private, err := json.Marshal(spec)
	if err != nil {
		return reply{}, err
	}
	sealed, err := legacyobject.SealCredential(s.credentialKey, owner, string(private))
	if err != nil {
		return reply{}, modelError("当前环境未配置可用的凭据加密密钥")
	}
	now := time.Now()
	stamp := now.Format(timeFormat)
	// The provider expects a timestamp in the stack name. Persist the actual
	// name before the first send. It must not change on worker restart.
	name, err := reserveCSBStackName(ctx, tx, reader, s.csbOwner(app, id, taskID), now)
	if err != nil {
		return reply{}, err
	}
	order := document{"id": id, "appId": app, "createBy": actor, "csbActor": actor, "createTime": stamp, "lastUpdateTime": stamp,
		"orderId": spec.OrderID, "stackName": name,
		"executor": nativeCSBExecutor, "csbScope": reader.writeScope, "csbTaskId": taskID,
		"template": spec.Template, "version": spec.Version, "macNum": spec.Number, "macAliasName": spec.Alias,
		"status": "running", "providerPhase": csbSaveQueued, "providerStatus": "queued", "csbReviewStartedAt": workerTimestamp(now)}
	task := document{"taskId": taskID, "appId": app, "opsId": id, "taskType": "createEC2", "taskName": "开通云主机",
		"status": "create", "timeOut": spec.Timeout, "createTime": stamp, "createBy": actor, "orderBy": 1,
		"execBody": document{"requestTag": tag, "sealedCredential": base64.StdEncoding.EncodeToString(sealed)}}
	if spec.DeployApp != "" {
		if err := s.attachCSBDeployment(ctx, tx, app, order, spec); err != nil {
			return reply{}, err
		}
	}
	preserveSubscriptionIdentity(r, order)
	if err := s.attachCSBSubscription(ctx, tx, app, order, subscription); err != nil {
		return reply{}, err
	}
	if err := saveCSBOrder(ctx, tx, order, task); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "resource.stack.csb.create", id)
	return answer, nil
}

func saveCSBOrder(ctx context.Context, tx *sql.Tx, order, step document) error {
	if order.string("subscriptionReportStatus") == "waiting" && csbReportOutcome(order) != "" {
		order["subscriptionReportStatus"] = "queued"
	}
	if err := saveDocument(ctx, tx, resourceTaskFamily, step.string("taskId"), step); err != nil {
		return err
	}
	return saveDocument(ctx, tx, resourceOrderFamily, order.string("id"), order)
}

func (s service) csbSaveBody(app string, order, step document) ([]byte, error) {
	body := objectField(step, "execBody")
	sealed, err := base64.StdEncoding.DecodeString(body.string("sealedCredential"))
	if err != nil {
		return nil, modelError("订单凭据与本环境不一致")
	}
	raw, err := legacyobject.OpenCredential(s.credentialKey, s.csbCredentialOwner(app, order.string("id")), sealed)
	if err != nil {
		return nil, modelError("无法读取本订单的云主机凭据")
	}
	var spec csbOrderSpec
	if json.Unmarshal([]byte(raw), &spec) != nil || spec.Password == "" || spec.OrderID != order.string("orderId") ||
		spec.Template != order.string("template") || spec.Version != order.string("version") ||
		spec.DeployApp != order.string("deployAppId") || spec.DeployConfig != order.string("deployConfId") ||
		spec.Number != order.string("macNum") || spec.Alias != order.string("macAliasName") || spec.Timeout != step.string("timeOut") {
		return nil, modelError("云主机规格与本次受理的订单不一致")
	}
	return json.Marshal(document{"stackName": order["stackName"], "description": "liveops open service!",
		"template": order["template"], "version": order["version"], "content": document{"inputs": document{
			"macNum":       document{"defaultValue": "1", "type": "number", "value": order["macNum"]},
			"macAliasName": document{"value": order["macAliasName"]}, "rootPwd": document{"value": spec.Password}}}})
}
