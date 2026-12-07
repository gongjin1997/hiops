package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

const resourceNetworkFamily = "op_service_vpcs_t"
const hwcResourceExecutor = "cloud-hwc"

func (s service) openResourceStackV2(r *http.Request, in document) (reply, error) {
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	order, err := readResourceOrderV2(in, app, actor)
	if err != nil {
		return reply{}, err
	}
	if binding, ok := ctx.Value(subscriptionIdentityKey{}).(subscriptionIngressBinding); ok && binding.Service != order.string("serviceName") {
		return reply{}, modelError("当前服务身份不可开通该服务")
	}
	preserveSubscriptionIdentity(r, order)
	if s.provider == nil || s.provider.cloudRuntime == nil {
		return reply{}, modelError("未配置华为云开通服务提供方")
	}
	cloud := s.provider.cloudRuntime
	cfg := cloud.catalog
	if cfg.HWCVPCKey == "" || cfg.HWCSubnetKey == "" || cfg.HWCProject == "" || cfg.HWCRegion == "" || cfg.OrderAccountID == "" {
		return reply{}, modelError("未配置开通服务 VPC、子网、区域或操作账号")
	}
	order["hwProjectIdByOp"], order["regionByOp"] = cfg.HWCProject, cfg.HWCRegion
	order, network, task, account, err := s.reserveResourceStackV2(ctx, app, order)
	if err != nil {
		return reply{}, err
	}
	if task != nil {
		if err := s.openHWCNetwork(ctx, app, order, task, network, account); err != nil {
			return reply{}, err
		}
		if err := s.submitPendingHWCInstances(ctx, app, order.string("id")); err != nil {
			return reply{}, err
		}
		s.record(r, "resource.stack.open", order.string("id"))
	}
	return reply{Code: "200", Fields: document{"stackId": order["id"]}}, nil
}

func readResourceOrderV2(in document, app, actor string) (document, error) {
	if app == "" || actor == "" || in.string("appId") != "" && in.string("appId") != app {
		return nil, modelError("当前应用无权开通该服务")
	}
	now := time.Now().Format(timeFormat)
	order := document{
		"appId": app, "createBy": actor, "createTime": now, "createDate": now, "status": "running",
		"executor": hwcResourceExecutor, "providerPhase": "network",
	}
	for _, name := range []string{"enterpriseId", "hwcloud", "hwProjectId", "serviceName", "hwVpcId", "hwSubNetId"} {
		if field := in.string(name); field != "" {
			order[name] = field
		}
	}
	if items := in.objects("data"); len(items) > 0 {
		if len(items) != 1 {
			return nil, modelError("一次仅可开通一个服务")
		}
		attrs := objectField(items[0], "attributes")
		private := objectField(attrs, "private_attrs")
		for target, source := range map[string]string{
			"enterpriseId": "enterprise_id", "hwcloud": "hc_domain_id", "hwProjectId": "hc_project_id",
			"serviceName": "service_name", "hwVpcId": "hc_vpc_id", "hwSubNetId": "hc_vpc_subnet_id",
		} {
			if value := private.string(source); value != "" {
				order[target] = value
			}
		}
		root, leaf := attrs.string("subscription_id"), attrs.string("sub_subscription_id")
		if root != "" || leaf != "" {
			if !validCloudComputeID(root) || !validCloudComputeID(leaf) {
				return nil, modelError("资源订购标识不完整")
			}
			resources, err := resourceSubscriptionHRNs(attrs["resource_hrns"])
			if err != nil {
				return nil, err
			}
			order["subScription"] = document{"type": items[0].string("type"), "attributes": document{
				"subId": root, "childSubId": leaf, "resourceHrns": resources, "status": "pending",
			}}
			order["subSubscriptionId"] = leaf
		}
	}
	for _, name := range []string{"enterpriseId", "hwcloud", "hwProjectId", "serviceName"} {
		value := order.string(name)
		if strings.TrimSpace(value) == "" || len(value) > 255 || strings.ContainsAny(value, "\r\n\x00") {
			return nil, modelError("开通服务缺少企业、项目、云或服务名称")
		}
	}
	if vpc, subnet := order.string("hwVpcId"), order.string("hwSubNetId"); vpc != "" || subnet != "" {
		if !validCloudComputeID(vpc) || !validCloudComputeID(subnet) {
			return nil, modelError("请使用当前应用已登记的 VPC 和子网")
		}
	}
	dedupe := order.string("subSubscriptionId")
	if dedupe == "" {
		dedupe = strings.Join([]string{order.string("enterpriseId"), order.string("hwcloud"),
			order.string("hwProjectId"), order.string("serviceName")}, "\x00")
	}
	id := resourceNetworkID("service", app, dedupe)
	order["id"], order["stackName"] = id, "OpenService-"+order.string("serviceName")+"-"+id[:8]
	return order, nil
}

func (s service) reserveResourceStackV2(ctx context.Context, app string, order document) (document, document, document, document, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	defer tx.Rollback()
	id := order.string("id")
	existing, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if err == nil {
		for _, field := range []string{"enterpriseId", "hwcloud", "hwProjectId", "serviceName"} {
			if existing.string(field) != order.string(field) {
				return nil, nil, nil, nil, modelError("子订购标识已用于不同资源申请")
			}
		}
		if !resourceNetworkMatches(order, existing.string("hwVpcId"), existing.string("hwSubNetId")) {
			return nil, nil, nil, nil, modelError("已登记订单与所选网络不同")
		}
		return existing, nil, nil, nil, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, nil, err
	}
	spec, err := readOpenResourceSpec(ctx, tx, app, order)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	account, err := findDocument(ctx, tx, cloudAccountFamily, s.provider.cloudRuntime.catalog.OrderAccountID, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, nil, modelError("当前应用未登记开通服务的云操作账号")
	}
	if err != nil {
		return nil, nil, nil, nil, err
	}
	networkID := resourceNetworkID("network", app, account.string("id"), order.string("enterpriseId"), order.string("hwProjectIdByOp"),
		order.string("regionByOp"), spec.string("cidr_vpc"), spec.string("cidr_subNet"), spec.string("gateway_ip"))
	network, err := findDocument(ctx, tx, resourceNetworkFamily, networkID, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		if !resourceNetworkMatches(order, "", "") {
			return nil, nil, nil, nil, modelError("当前应用未登记所选 VPC 和子网")
		}
		network = document{"id": networkID, "appId": app, "status": "reserved", "enterpriseId": order["enterpriseId"],
			"vpcName": "vpc-" + networkID[:16], "subNetName": "subNet-" + networkID[:16]}
		for _, field := range []string{"cidr_vpc", "cidr_subNet", "gateway_ip"} {
			network[field] = spec[field]
		}
		if err := saveDocument(ctx, tx, resourceNetworkFamily, networkID, network); err != nil {
			return nil, nil, nil, nil, err
		}
	} else if err != nil {
		return nil, nil, nil, nil, err
	} else if network.string("status") != "ready" {
		return nil, nil, nil, nil, modelError("当前网络正在申请或待核对，请查询已提交的资源订单")
	} else if !resourceNetworkMatches(order, network.string("vpcid"), network.string("subNetId")) {
		return nil, nil, nil, nil, modelError("当前应用未登记所选 VPC 和子网")
	}

	var first document
	for i, kind := range []string{"createEC2", "initAgent", "deployApp", "reportSubResult"} {
		taskID := resourceNetworkID(id, kind)
		names := []string{"创建新资源", "初始化服务器Agent", "开通服务", "上报订阅结果"}
		task := document{"taskId": taskID, "opsId": id, "appId": app, "taskName": names[i], "taskType": kind, "orderBy": i + 1,
			"executor": hwcResourceExecutor, "status": "create", "timeOut": "1500", "createBy": order["createBy"], "createDate": order["createTime"]}
		if i == 0 {
			first = task
			task["status"] = "running"
			task["providerPhase"] = "network"
		}
		if kind == "deployApp" {
			task["execBody"] = document{"appModuleId": order["deployAppId"], "deployConfId": order["deployConfId"]}
		}
		if err := saveDocument(ctx, tx, resourceTaskFamily, taskID, task); err != nil {
			return nil, nil, nil, nil, err
		}
	}
	order["networkId"] = networkID
	order["cloudAccountId"] = account["id"]
	if err := saveDocument(ctx, tx, resourceOrderFamily, id, order); err != nil {
		return nil, nil, nil, nil, err
	}
	return order, network, first, account, tx.Commit()
}

func readOpenResourceSpec(ctx context.Context, tx *sql.Tx, app string, order document) (document, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'serverName'=$3 LIMIT 2",
		openServiceFamily, app, order.string("serviceName"))
	if err != nil {
		return nil, err
	}
	matches, err := readDocuments(rows, "modeId")
	if err != nil {
		return nil, err
	}
	if len(matches) != 1 {
		return nil, modelError("当前应用没有唯一匹配的开通服务模板")
	}
	model := matches[0]
	spec := objectField(objectField(model, "machineInfo"), "value")
	if spec == nil {
		return nil, modelError("开通服务模板缺少云主机规格")
	}
	count, countErr := strconv.ParseInt(spec.string("machineNum"), 10, 32)
	size, sizeErr := strconv.ParseInt(spec.string("volumeSize"), 10, 32)
	if countErr != nil || sizeErr != nil || count < 1 || size < 1 {
		return nil, modelError("开通服务的机器数量或磁盘容量无效")
	}
	for _, key := range []string{"machineName", "region", "availability_zone", "imageRef", "flavorRef"} {
		if value := spec.string(key); strings.TrimSpace(value) == "" || len(value) > 255 || strings.ContainsAny(value, "\r\n\x00") {
			return nil, modelError("开通服务缺少有效的机器默认规格")
		}
	}
	vpc, vpcErr := netip.ParsePrefix(spec.string("cidr_vpc"))
	subnet, subnetErr := netip.ParsePrefix(spec.string("cidr_subNet"))
	gateway, gatewayErr := netip.ParseAddr(spec.string("gateway_ip"))
	if vpcErr != nil || subnetErr != nil || gatewayErr != nil || !vpc.Addr().Is4() || !subnet.Addr().Is4() ||
		vpc.Bits() > subnet.Bits() || !vpc.Contains(subnet.Masked().Addr()) || !subnet.Contains(gateway) {
		return nil, modelError("VPC、子网或网关地址配置无效")
	}
	spec["cidr_vpc"], spec["cidr_subNet"], spec["gateway_ip"] = vpc.Masked().String(), subnet.Masked().String(), gateway.String()
	if err := validateOpenResourceConfig(ctx, tx, app, model.string("appModelID"), model.string("configID")); err != nil {
		return nil, err
	}
	order["deployAppId"], order["deployConfId"] = model["appModelID"], model["configID"]
	for target, key := range map[string]string{"macNum": "machineNum", "macAliasName": "machineName", "region": "region",
		"availabilityZone": "availability_zone", "imageRef": "imageRef", "volumeSize": "volumeSize", "flavorRef": "flavorRef"} {
		order[target] = spec[key]
	}
	return spec, nil
}

func validateOpenResourceConfig(ctx context.Context, tx *sql.Tx, app, templateID, configID string) error {
	model, err := findDocument(ctx, tx, modelFamily, templateID, "amId", app, true)
	if errors.Is(err, sql.ErrNoRows) {
		return modelError("开通服务引用的应用模板不可访问")
	}
	if err != nil {
		return err
	}
	var present bool
	if err := tx.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM legacy_config_center_docs WHERE kind='ops_configlabel_t' AND id=$1 AND payload->>'appId'=$2)",
		configID, app).Scan(&present); err != nil {
		return err
	}
	if !present {
		return modelError("开通服务引用的配置标签不可访问")
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT id,payload FROM legacy_config_center_docs WHERE kind='ops_configparams_t' AND payload->>'confId'=$1"+
			" AND (payload->>'appId' IS NULL OR payload->>'appId'=$2)", configID, app)
	if err != nil {
		return err
	}
	values, err := readDocuments(rows, "paramsId")
	if err != nil {
		return err
	}
	types := make(map[string]string, len(values))
	for _, v := range values {
		types[v.string("key")] = v.string("type")
	}
	for _, declared := range model.objects("stepParams") {
		if typ := types[declared.string("name")]; typ == "" || typ != declared.string("type") {
			return modelError("开通服务配置缺少应用模板声明的同类型参数")
		}
	}
	return nil
}

func resourceNetworkMatches(order document, vpc, subnet string) bool {
	if order.string("hwVpcId") == "" && order.string("hwSubNetId") == "" {
		return true
	}
	return order.string("hwVpcId") == vpc && order.string("hwSubNetId") == subnet
}

func resourceNetworkID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}
