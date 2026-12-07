package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"

	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacyobject"
)

const csbAppExecutor = "csb-order-app"
const csbDeployQueued = "csb-deploy-queued"
const csbDeployRunning = "csb-deploy-running"
const csbDeployFailed = "csb-deploy-failed"
const csbDeployTimeout = "csb-deploy-timeout"
const csbDeployStopped = "csb-deploy-stopped"
const csbDeployAction = DeployPrefix + "/deployApp"
const csbLocalAppPrefix = "csb-local-app:"
const csbAppPlugin = "local-order-application"

func isNativeCSB(executor string) bool {
	return executor == nativeCSBExecutor || executor == csbAppExecutor
}

type csbDeploySnapshot struct {
	Models    map[string]document `json:"models"`
	Params    []document          `json:"params"`
	Site      string              `json:"site"`
	Protected bool                `json:"protected,omitempty"`
}

func (s service) csbDeployAccess(ctx context.Context, tx *sql.Tx, actor string, stable bool) (bool, error) {
	for _, route := range []string{CSBOrderPath, csbDeployAction, Prefix + "/query", DeployPrefix + "/queryConfigs", legacyconfigcenter.ManagerPrefix + "/replaceConfigsByHost"} {
		ok, err := s.canDeployStack(ctx, tx, actor, route, stable)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

func (s service) csbOrderConfigs(ctx context.Context, tx *sql.Tx, app, label string) ([]document, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM legacy_config_center_docs WHERE kind='ops_configlabel_t' AND id=$1 AND payload->>'appId'=$2)`, label, app).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, modelError("当前环境找不到所选的配置标签")
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,jsonb_build_object('key',payload->'key','type',payload->'type','value',payload->'value')
 FROM legacy_config_center_docs WHERE kind='ops_configparams_t'
 AND coalesce(nullif(payload->>'confId',''),payload->>'lId')=$1 AND coalesce(nullif(payload->>'appId',''),$2)=$2
 ORDER BY sequence,id LIMIT 10000`, label, app)
	if err != nil {
		return nil, err
	}
	params, err := readDocuments(rows, "paramsId")
	if err != nil {
		return nil, err
	}
	if len(params) == 0 || len(params) >= 10000 {
		return nil, modelError("所选配置标签需要包含可替换的参数，且不能超过 9999 项")
	}
	return params, nil
}

// Retain only input declared by the selected model. The original replacement
// response used the last entry for a duplicate key.
func (s service) csbModelParams(ctx context.Context, tx *sql.Tx, actor string, model document, rows []document) ([]document, bool, error) {
	byKey := map[string]document{}
	for _, row := range rows {
		byKey[row.string("key")] = row
	}
	var params []document
	protected := false
	for _, decl := range model.objects("stepParams") {
		key := decl.string("name")
		row := byKey[key]
		if key == "" || row == nil || row["value"] == nil {
			return nil, false, modelError("配置标签缺少应用模板声明的参数")
		}
		p := document{"key": key, "type": row["type"], "value": row["value"]}
		if p.string("type") == "pwd" {
			if !protected {
				ok, err := s.canDeployStack(ctx, tx, actor, legacyconfigcenter.ManagerPrefix+"/queryConfigs", true)
				if err != nil {
					return nil, false, err
				}
				if !ok {
					return nil, false, modelError("当前账号没有本环境配置密码的读取权限")
				}
				protected = true
			}
			if strings.HasPrefix(p.string("value"), legacyobject.AESValuePrefix) {
				plain, err := legacyobject.DecryptValue(p.string("value"), []byte(s.configWorkKey))
				if err != nil {
					return nil, false, modelError("无法解密所选环境的配置密码")
				}
				p["value"] = plain
			}
		}
		params = append(params, p)
	}
	return params, protected, nil
}

func (snap *csbDeploySnapshot) inputs(model string, hosts map[string]any) (map[string]document, error) {
	rows := make([]map[string]any, len(snap.Params))
	for i, param := range snap.Params {
		rows[i] = maps.Clone(param)
	}
	if err := legacyconfigcenter.RenderHostConfigValues(rows, hosts); err != nil {
		return nil, modelError("部署配置中的主机引用与订单节点不一致")
	}
	inputs := map[string]document{}
	for _, p := range rows {
		key, ok := p["key"].(string)
		if !ok || key == "" {
			return nil, modelError("配置参数名为空")
		}
		inputs[key] = document{"name": key, "key": key, "type": p["type"], "value": p["value"]}
	}
	for _, decl := range snap.Models[model].objects("stepParams") {
		if p := inputs[decl.string("name")]; !modelParameterMatches(snap.Models[model], decl, p) {
			return nil, modelError("部署配置与应用模板声明的参数类型不一致")
		}
	}
	return inputs, nil
}

func (s service) csbDeploymentPlan(ctx context.Context, tx *sql.Tx, app string, order document, snap *csbDeploySnapshot, hosts map[string]any, capture bool) (*deploymentJob, string, error) {
	id := order.string("deployAppId")
	load := func(ctx context.Context, tx *sql.Tx, app, modelID string) (document, error) {
		if m := snap.Models[modelID]; m != nil && m.string("appId") == app && m.string("amId") == modelID {
			return m, nil
		}
		if !capture {
			return nil, modelError("订单受理时未登记该应用模板")
		}
		m, err := findDocument(ctx, tx, modelFamily, modelID, "amId", app, false)
		if err == nil {
			snap.Models[modelID] = m
		}
		return m, err
	}
	inputs, err := snap.inputs(id, hosts)
	if err != nil {
		return nil, "", err
	}
	args := document{"jobName": "OpenService_system", "regions": order["deployConfId"], "opsId": order["id"], "timeOut": order["csbDeployTimeOut"]}
	p, err := buildDeploymentJobFrom(ctx, tx, app, order.string("csbActor"), args, id, "", "", inputs, map[string]bool{}, new(int), true, nil, load)
	if err != nil {
		return nil, "", err
	}
	binding, err := s.deploymentRuntimeBinding(ctx, tx, app, order.string("csbActor"), csbDeployAction, []*deploymentJob{p})
	if err != nil {
		return nil, "", err
	}
	if binding == "" {
		if err := resolveStandaloneControlSkips(p); err != nil {
			return nil, "", err
		}
		binding = csbLocalAppPrefix + resourceNetworkID(s.parameterEnvironment, app)
	}
	site := resourceNetworkID(binding, p.masterBinding, p.stackBinding, p.elbCreateBinding, p.modelEC2Binding)
	if p.ecsBinding != "" {
		site = resourceNetworkID(site, p.ecsBinding, xacOutputDigest(p.ecsTargets))
	}
	if p.eksBinding != "" {
		site = resourceNetworkID(site, p.eksBinding, xacOutputDigest(p.eksTargets))
	}
	if p.componentBinding != "" {
		site = resourceNetworkID(site, p.componentBinding, xacOutputDigest(p.componentTargets))
	}
	if p.ecrBinding != "" {
		site = resourceNetworkID(site, p.ecrBinding)
	}
	if p.xacBinding != "" {
		site = resourceNetworkID(site, p.xacBinding)
	}
	if p.minionBinding != "" {
		site = resourceNetworkID(site, p.minionBinding)
	}
	if p.basementBinding != "" {
		site = resourceNetworkID(site, p.basementBinding)
	}
	if capture {
		snap.Site = site
	} else if snap.Site != site {
		return nil, "", modelError("环境部署目标已变更，请核对本订单")
	}
	p.job["csbDeployTaskId"] = order["csbDeployTaskId"]
	return p, binding, nil
}

func (s service) csbSnapshotOwner(app string, order document) string {
	return resourceNetworkID("csb-order-app-input", s.parameterEnvironment, app, order.string("id"), order.string("csbDeployTaskId"), order.string("deployAppId"), order.string("deployConfId"))
}

func (s service) attachCSBDeployment(ctx context.Context, tx *sql.Tx, app string, order document, spec csbOrderSpec) error {
	actor := order.string("csbActor")
	allowed, err := s.csbDeployAccess(ctx, tx, actor, true)
	if err != nil {
		return err
	}
	if !allowed {
		return modelError("当前账号没有本环境应用部署或配置替换权限")
	}
	model, err := findDocument(ctx, tx, modelFamily, spec.DeployApp, "amId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return modelError("当前环境找不到所选的应用模板")
	}
	if err != nil {
		return err
	}
	rows, err := s.csbOrderConfigs(ctx, tx, app, spec.DeployConfig)
	if err != nil {
		return err
	}
	params, protected, err := s.csbModelParams(ctx, tx, actor, model, rows)
	if err != nil {
		return err
	}
	snap := csbDeploySnapshot{Models: map[string]document{spec.DeployApp: model}, Params: params, Protected: protected}
	taskID := resourceNetworkID("csb-order-deploy-v1", order.string("id"))
	order["executor"], order["deployAppId"], order["deployConfId"], order["csbDeployTaskId"] = csbAppExecutor, spec.DeployApp, spec.DeployConfig, taskID
	// The original application job used the application's default of 180 seconds.
	// The resource step's timeout is independently measured in ten-second ticks.
	order["csbDeployTimeOut"] = "180"
	count, _ := strconv.Atoi(spec.Number)
	hosts := map[string]any{}
	for i := 1; i <= count; i++ {
		n := strconv.Itoa(i)
		hosts["VM"+n] = map[string]any{"hostName": "vm-" + n, "ip": "192.0.2." + n}
	}
	if _, _, err := s.csbDeploymentPlan(ctx, tx, app, order, &snap, hosts, true); err != nil {
		return err
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	if len(raw) > 4<<20 {
		return modelError("应用部署所需的模板和配置超过订单大小上限")
	}
	sealed, err := legacyobject.SealCredential(s.credentialKey, s.csbSnapshotOwner(app, order), string(raw))
	if err != nil {
		return modelError("当前环境无法加密部署配置")
	}
	step := document{"appId": app, "taskId": taskID, "opsId": order["id"], "taskType": "deployApp", "taskName": "部署应用", "status": "create", "createBy": actor, "createTime": order["createTime"], "orderBy": 3, "timeOut": spec.Timeout,
		"execBody": document{"usesPassword": protected, "snapshot": base64.StdEncoding.EncodeToString(sealed), "appModuleId": spec.DeployApp}}
	return saveDocument(ctx, tx, resourceTaskFamily, taskID, step)
}
