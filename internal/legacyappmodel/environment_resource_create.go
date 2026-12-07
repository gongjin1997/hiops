package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const environmentResourceExecutor = "cloud-environment"

type environmentTask struct {
	order int
	data  document
}

func (s service) initializeEnvironmentResources(r *http.Request, in document) (reply, error) {
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	if app == "" || actor == "" {
		return reply{}, modelError("缺少当前应用或操作人")
	}
	for _, field := range []string{"enterprise", "account", "projectId"} {
		value := in.string(field)
		if strings.TrimSpace(value) == "" || len(value) > 255 || strings.ContainsAny(value, "\r\n\x00") {
			return reply{}, modelError("初始化环境参数 " + field + " 无效")
		}
	}
	for _, label := range []string{"enterpriseName", "accountName", "projectName"} {
		value := in.string(label)
		if utf8.RuneCountInString(value) > 64 || !stackGroupName.MatchString(value) {
			return reply{}, modelError("初始化环境名称 " + label + " 无效")
		}
	}
	order, first, err := s.reserveEnvironmentResources(ctx, app, actor, in)
	if err != nil {
		return reply{}, err
	}
	if first != nil {
		if err := s.submitTenantResourceTask(ctx, app, order, first); err != nil {
			return reply{}, err
		}
		s.record(r, "resource.environment.initialize", order.string("id"))
	}
	return reply{Code: "200", Data: order}, nil
}

func (s service) reserveEnvironmentResources(ctx context.Context, app, actor string, in document) (document, document, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx,
		"SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2"+
			" AND ($3='' OR id=$3) AND payload#>>'{tenantObject,enterprise}'=$4"+
			" AND payload#>>'{tenantObject,account}'=$5 LIMIT 2",
		tenantManagerFamily, app, in.string("id"), in.string("enterprise"), in.string("account"))
	if err != nil {
		return nil, nil, err
	}
	matches, err := readDocuments(rows, "id")
	if err != nil {
		return nil, nil, err
	}
	if len(matches) != 1 {
		return nil, nil, modelError("当前应用没有唯一匹配的企业初始化配置")
	}
	manager := matches[0]
	root := objectField(manager, "tenantObject")
	primary := objectField(manager, "e4pObject")
	e4x := objectField(manager, "e4xObject")
	if root == nil || primary == nil || e4x == nil || objectField(primary, "regionInfo").string("projectId") != in.string("projectId") {
		return nil, nil, modelError("当前项目与企业初始化配置不一致")
	}
	// Migrations can preserve the order ID solely as the document primary key.
	var priorID string
	var loaded []byte
	err = tx.QueryRowContext(ctx, `SELECT id,payload FROM liveops_deployment_doc o WHERE family=$1 AND payload->>'appId'=$2
 AND payload->>'projectId'=$5 AND (
  (payload->>'executor'=$3 AND payload->>'tenantManagerId'=$4 AND payload->>'status' IN ('running','unconfirmed','fail'))
  OR ((coalesce(payload->>'executor','')='' OR payload->>'historicalResourceOrder'='true') AND payload->>'enterpriseId'=$6 AND payload->>'account'=$7
      AND (coalesce(payload->>'tenantManagerId','')='' OR payload->>'tenantManagerId'=$4)
      AND payload->>'status' IN ('create','running','unconfirmed','fail','stop','timeout')
      AND EXISTS (SELECT 1 FROM liveops_deployment_doc t WHERE t.family=$8 AND t.payload->>'opsId'=o.id
      AND coalesce(nullif(t.payload->>'appId',''),$2)=$2 AND t.payload->>'taskType'='createHedsEC2')))
 ORDER BY seq DESC LIMIT 1`,
		resourceOrderFamily, app, environmentResourceExecutor, manager.string("id"), in.string("projectId"),
		in.string("enterprise"), in.string("account"), resourceTaskFamily).Scan(&priorID, &loaded)
	if err == nil {
		order, err := decodeDocument(loaded)
		if err != nil {
			return nil, nil, err
		}
		order["id"] = priorID
		if err := s.admitImportedResourceOrder(ctx, tx, app, actor, environmentResourceExecutor, order); err != nil {
			return nil, nil, err
		}
		return order, nil, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	if !s.canCreateResourceCompute() {
		return nil, nil, modelError("未配置环境初始化云主机提供方")
	}
	tasks, err := buildEnvironmentTasks(ctx, tx, app, root, primary, e4x)
	if err != nil {
		return nil, nil, err
	}
	if len(tasks) == 0 || tasks[0].data.string("taskType") != "createHedsEC2" {
		return nil, nil, modelError("环境初始化缺少可用的云资源申请")
	}
	now, id := time.Now().Format(timeFormat), uuid()
	order := document{
		"id": id, "appId": app, "executor": environmentResourceExecutor, "providerPhase": "provision", "status": "running",
		"createBy": actor, "createTime": now, "lastUpdateBy": actor, "lastUpdateTime": now, "tenantManagerId": manager.string("id"),
		"enterpriseId": in["enterprise"], "enterpriseName": in["enterpriseName"],
		"projectId": in["projectId"], "projectName": in["projectName"], "account": in["account"], "accountName": in["accountName"],
	}
	for i, item := range tasks {
		task, taskID := item.data, uuid()
		task["taskId"], task["opsId"], task["appId"], task["executor"] = taskID, id, app, environmentResourceExecutor
		task["createDate"], task["createBy"], task["orderBy"], task["status"] = now, actor, item.order, "create"
		task["timeOut"] = "1500"
		if i == 0 {
			task["status"] = "dispatching"
		}
		if err := saveDocument(ctx, tx, resourceTaskFamily, taskID, task); err != nil {
			return nil, nil, err
		}
	}
	if err := saveDocument(ctx, tx, resourceOrderFamily, id, order); err != nil {
		return nil, nil, err
	}
	return order, tasks[0].data, tx.Commit()
}

func buildEnvironmentTasks(ctx context.Context, tx *sql.Tx, app string, root, primary, e4x document) ([]environmentTask, error) {
	regions := []struct{ region, identity document }{{e4x, objectField(e4x, "e4xTenant")}, {primary, root}}
	for _, sec := range primary.objects("otherSecurityAreas") {
		regions = append(regions, struct{ region, identity document }{sec, root})
	}
	tasks := []environmentTask{
		{2, document{"taskType": "initEnv", "taskName": "初始资源环境"}},
		{3, document{"taskType": "reportMaster", "taskName": "保存Master信息"}},
	}
	for _, area := range regions {
		placement := objectField(area.region, "regionInfo")
		for _, service := range area.region.objects("serviceList") {
			if len(tasks) >= 1000 {
				return nil, modelError("初始化任务数量超过限制")
			}
			mode := strings.ToLower(service.string("e4Type"))
			rank, name := 5, service.string("appModuleName")
			switch {
			case strings.Contains(mode, "master"):
				rank, name = 0, "申请Master资源"
			case strings.Contains(mode, "e4x"):
				rank, name = 1, "申请E4x资源"
			}
			if rank == 5 {
				modelID := service.string("appModuleId")
				if _, err := findDocument(ctx, tx, modelFamily, modelID, "amId", app, true); errors.Is(err, sql.ErrNoRows) {
					return nil, modelError("初始化部署模板不存在或不可访问")
				} else if err != nil {
					return nil, err
				}
				exec := document{"appModuleId": modelID, "appModuleName": name, "appid": app}
				tasks = append(tasks, environmentTask{rank, document{"taskType": "deployApp", "taskName": name, "execBody": exec}})
				continue
			}
			req := environmentEC2Request(area.identity, placement, service)
			spec, err := buildEC2Task(ctx, tx, app, req)
			if err != nil {
				return nil, err
			}
			if _, err := resolveEC2CloudAccount(ctx, tx, app, spec); err != nil {
				return nil, err
			}
			req["volumes"], req["imageVolumes"], req["extend_param"] = spec["volumes"], spec["imageVolumes"], spec["extendParam"]
			tasks = append(tasks, environmentTask{rank, document{"taskType": "createHedsEC2", "taskName": name, "execBody": req}})
		}
	}
	sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].order < tasks[j].order })
	return tasks, nil
}

func environmentEC2Request(tenant, region, svc document) document {
	az, securityArea, project := svc.string("customAz"), svc.string("customSecurityArea"), svc.string("appid")
	if az == "" {
		az = region.string("availabilityZone")
	}
	if securityArea == "" {
		securityArea = region.string("securityArea")
	}
	if project == "" {
		project = region.string("projectId")
	}
	return document{
		"nonEc2TempId": true, "enterprise": tenant["enterprise"], "enterpriseName": tenant["enterpriseName"],
		"account": tenant["account"], "accountName": tenant["accountName"], "appid": project, "project_id": region["projectId"],
		"number": svc["number"], "az": az, "security_area": securityArea, "region": region["region"], "bizType": region["bizType"],
		"flavor": svc["flavor"], "flavorType": svc["flavorType"], "image_id": svc["imageId"], "alias": svc["alias"],
		"imageVolumes": svc["imageVolumes"], "volumes": svc["volumes"], "extend_param": svc["extendParam"], "modeType": svc["e4Type"],
	}
}
