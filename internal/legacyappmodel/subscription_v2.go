package legacyappmodel

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var subscriptionPathPart = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

type v2SubscriptionSettings struct {
	kind   int
	pkg    string
	plugin string
	env    document
}

func parseV2Subscription(raw string) (v2SubscriptionSettings, error) {
	if len(raw) > 128<<10 {
		return v2SubscriptionSettings{}, modelError("订购参数异常，配置超出大小限制")
	}
	decoder := yaml.NewDecoder(strings.NewReader(raw))
	var env map[string]any
	if err := decoder.Decode(&env); err != nil || env == nil || decoder.Decode(new(any)) != io.EOF {
		return v2SubscriptionSettings{}, modelError("订购参数异常，配置须为单个 YAML 对象")
	}
	envJSON, err := json.Marshal(env)
	if err != nil {
		return v2SubscriptionSettings{}, modelError("订购参数异常，配置无法转换为标准 JSON")
	}
	data, err := decodeDocument(envJSON)
	if err != nil {
		return v2SubscriptionSettings{}, err
	}
	num, err := strconv.Atoi(data.string("subscribe_type"))
	if err != nil || num != 1 && num != 2 {
		return v2SubscriptionSettings{}, modelError("订购参数异常，订购类型须为 1 或 2")
	}
	pkg := data.string("package")
	if len(pkg) > 255 || strings.TrimSpace(pkg) == "" {
		return v2SubscriptionSettings{}, modelError("订购参数异常，缺少订购包")
	}
	plugin := data.string("plugin_type")
	if plugin == "" {
		plugin = "saltstack"
	}
	return v2SubscriptionSettings{kind: num, pkg: pkg, plugin: plugin, env: data}, nil
}

func (s service) receiveV2Subscription(r *http.Request, serviceName string, order, attributes document, subscription, subID, project, raw string) (reply, error) {
	settings, err := parseV2Subscription(raw)
	if err != nil {
		return reply{}, err
	}
	collaborationProject := fieldAlias(attributes, "subscribe_project_id", "subscribeProjectId")
	if collaborationProject == "" || len(collaborationProject) > 255 || !groupKey.MatchString(collaborationProject) {
		return reply{}, modelError("协同项目id不能为空或无效")
	}
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	if designated := fieldAlias(attributes, "service_project_id", "serviceProjectId"); designated != "" && designated != app {
		return reply{}, modelError("订购应用与当前应用不一致")
	}
	requestBytes, err := json.Marshal(order)
	if err != nil {
		return reply{}, err
	}
	idDigest := sha256.Sum256([]byte(app + "\x00" + subID))
	id := hex.EncodeToString(idDigest[:16])
	digest := fmt.Sprintf("%x", sha256.Sum256(requestBytes))
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	previous, err := findDocument(ctx, tx, subscriptionFamily, id, "id", app, false)
	if err == nil {
		if previous.string("requestDigest") == digest && previous.string("service") == serviceName && previous.string("status") == "success" {
			if err := tx.Commit(); err != nil {
				return reply{}, err
			}
			if previous.string("executor") == "local-control" {
				s.reportCompletedLocalSubscription(r, id)
			}
			return reply{Code: "200", Message: "订购接收成功"}, nil
		}
		return reply{}, modelError("重复订购或请求与原记录不一致")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return reply{}, err
	}
	var configRaw []byte
	err = tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND payload->>'service'=$3 AND payload->>'subscribeType'=$4 AND payload->>'pkg'=$5 ORDER BY seq LIMIT 1`,
		subscribeConfigFamily, app, serviceName, strconv.Itoa(settings.kind), settings.pkg).Scan(&configRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("服务订购未配置")
	}
	if err != nil {
		return reply{}, err
	}
	config, err := decodeDocument(configRaw)
	if err != nil {
		return reply{}, err
	}
	if config.string("groupId") == "" {
		return reply{}, modelError("订购配置未绑定运行组")
	}
	var duplicate bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1
 AND payload->>'appId'=$2 AND (payload->>'subSubscriptionId'=$3 OR (payload->>'service'=$4
 AND payload->>'projectId'=$5 AND payload->>'subscribeType'=$6
 AND payload->>'status' IN('dispatching','running','success'))))`, subscriptionFamily, app, subID, serviceName, project,
		strconv.Itoa(settings.kind)).Scan(&duplicate)
	if err != nil {
		return reply{}, err
	}
	if duplicate {
		return reply{}, modelError("重复订购")
	}
	memberInputs, err := mappedV2SubscriptionInputs(settings.env, config, attributes, app, collaborationProject)
	if err != nil {
		return reply{}, err
	}
	run, err := createLocalGroupRun(ctx, tx, app, actor, config.string("groupId"), "订购-"+subID, 1500, nil, memberInputs)
	if err != nil {
		return reply{}, err
	}
	now := time.Now().Format(timeFormat)
	publicAttributes := document{}
	for _, key := range stableSubscriptionAttributes {
		if value := attributes.string(key); value != "" {
			publicAttributes[key] = value
		}
	}
	publicAttributes["resource_hrns"] = publicSubscriptionResourceIDs(attributes)
	run["subscribeId"], run["subSubscribeId"] = subscription, subID
	if err := saveDocument(ctx, tx, modelGroupJobFamily, run.string("id"), run); err != nil {
		return reply{}, err
	}
	record := document{"id": id, "appId": app, "service": serviceName, "type": order["type"], "attributes": publicAttributes,
		"createdBy":      actor,
		"subscriptionId": subscription, "subSubscriptionId": subID, "projectId": project,
		"subscribeType": settings.kind, "pkg": settings.pkg, "pluginType": settings.plugin, "status": "success",
		"receiveTime": now, "updateTime": now, "requestDigest": digest, "groupId": config.string("groupId"),
		"jobId": run["id"], "executor": "local-control"}
	preserveSubscriptionIdentity(r, record)
	if err := saveDocument(ctx, tx, subscriptionFamily, id, record); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "subscription.receive.v2", id)
	s.reportCompletedLocalSubscription(r, id)
	return reply{Code: "200", Message: "订购接收成功"}, nil
}

func mappedV2SubscriptionInputs(env, config, attrs document, app, collaborationProject string) (map[string]map[string]document, error) {
	if objectField(objectField(env, "tenant"), "components") == nil {
		return nil, modelError("租户配置为空")
	}
	mapping := objectField(config, "mapping")
	out := make(map[string]map[string]document, len(mapping))
	for member, raw := range mapping {
		value, ok := raw.(string)
		scope, key, valid := strings.Cut(value, ".")
		if !ok || !valid || scope != "tenant" && scope != "op" || !subscriptionPathPart.MatchString(key) {
			return nil, modelError("订购组件映射无效")
		}
		section := objectField(env, scope)
		component := objectField(objectField(section, "components"), key)
		if component == nil {
			return nil, modelError("订购组件配置不存在")
		}
		merged := document{}
		for _, part := range []document{component, objectField(section, "enterprise"), objectField(objectField(env, "ec2template"), component.string("ec2template"))} {
			for k, v := range part {
				if _, exists := merged[k]; !exists {
					merged[k] = v
				}
			}
		}
		if value := merged.string("appid"); value == "" {
			merged["appid"] = app
			if scope == "tenant" {
				merged["appid"] = collaborationProject
			}
		}
		if scope == "tenant" {
			if enterprise := fieldAlias(attrs, "enterprise_id", "enterpriseId"); enterprise != "" {
				merged["enterprise"] = enterprise
			}
		}
		params := make(map[string]document, len(merged))
		for key, value := range merged {
			params[key] = document{"key": key, "value": value}
		}
		out[member] = params
	}
	return out, nil
}
