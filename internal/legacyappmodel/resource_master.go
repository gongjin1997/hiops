package legacyappmodel

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

func validateResourceMasterSettings(cfg CloudCatalogSettings) error {
	for _, key := range []string{cfg.MasterSaveKey, cfg.MasterQueryKey} {
		if strings.TrimSpace(key) == "" || len(key) > 255 || strings.ContainsAny(key, "\r\n\x00") {
			return errors.New("Master 登记需要已配置的保存及状态检查操作")
		}
	}
	if cfg.MasterSaveKey == cfg.MasterQueryKey || len(cfg.MasterAPIPattern) > 1024 || strings.Count(cfg.MasterAPIPattern, "e4xip") != 1 {
		return errors.New("Master 登记缺少独立操作或原 E4X 地址模板")
	}
	target, err := url.Parse(cfg.MasterAPIPattern)
	if err != nil || target.Hostname() != "e4xip" || target.User != nil || target.RawQuery != "" || target.Fragment != "" ||
		(target.Scheme != "https" && target.Scheme != "http") {
		return errors.New("Master API 地址模板必须使用登记的 E4X 主机")
	}
	return nil
}

type resourceMasterWork struct {
	app, order, task, actor, project, masterIP string
	phase, attempt, next                       string
	body                                       document
}

func (s service) refreshResourceMaster(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.MasterQueryKey == "" {
		return nil
	}
	var pending bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'status'='running'
 AND payload->>'providerPhase'='requires-master-registration')`, resourceOrderFamily, id, app).Scan(&pending); err != nil || !pending {
		return err
	}
	job, err := s.claimResourceMasterWork(ctx, app, id)
	if err != nil || job == nil {
		return err
	}
	cloud := s.provider.cloudRuntime
	key := cloud.catalog.MasterQueryKey
	if job.phase == "register" {
		key = cloud.catalog.MasterSaveKey
	}
	provider, requestErr := cloud.saltOperation(ctx, job.project, job.actor, key, job.body, 8*time.Second)
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	return s.saveResourceMasterResult(persist, job, provider, requestErr)
}

func (s service) claimResourceMasterWork(ctx context.Context, app, id string) (*resourceMasterWork, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", app, false)
	if err != nil {
		return nil, err
	}
	if order.string("status") != "running" || order.string("providerPhase") != "requires-master-registration" {
		return nil, nil
	}
	kind, init, next, project := "reportMaster", "initEnv", "requires-environment-deployment", order.string("projectId")
	switch order.string("executor") {
	case tenantResourceExecutor:
		kind, init, next, project = "check_Master_Status", "intstall_initEnv", "requires-cmdb-report", app
	case environmentResourceExecutor:
	default:
		return nil, nil
	}
	actor := fieldAlias(order, "lastUpdateBy", "createBy")
	if !validCloudComputeID(project) || len(actor) > 255 || actor == "" || strings.ContainsAny(actor, "\r\n\x00") {
		return nil, modelError("Master 登记缺少当前项目或操作人")
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'opsId'=$3 AND payload->>'executor'=$4
 AND payload->>'taskType' IN ($5,$6,'createHedsEC2','resouce_apply_E4x','resouce_apply_Master') ORDER BY seq LIMIT 103`,
		resourceTaskFamily, app, id, order.string("executor"), kind, init)
	if err != nil {
		return nil, err
	}
	tasks, err := readDocuments(rows, "taskId")
	if err != nil {
		return nil, err
	}
	var task, initialized document
	for _, row := range tasks {
		switch row.string("taskType") {
		case kind:
			task = row
		case init:
			initialized = row
		}
	}
	if initialized.string("status") != "success" || initialized.string("providerPhase") != "agent-confirmed" ||
		(task.string("status") != "create" && task.string("status") != "running") || len(tasks) > 102 {
		return nil, modelError("Master 登记缺少所属资源或 Agent 回执")
	}
	now := time.Now().UTC()
	if until, err := time.Parse(time.RFC3339Nano, task.string("masterLeaseUntil")); err == nil && now.Before(until) {
		return nil, nil
	}
	masterIP, edgeIP, area, err := resourceMasterTargets(tasks, initialized, order.string("executor"))
	if err != nil || masterIP == "" || edgeIP == "" {
		return nil, err
	}
	if order.string("executor") == environmentResourceExecutor && order.string("historicalResourceOrder") == "true" {
		matched := false
		for _, task := range tasks {
			for _, resource := range task.objects("resources") {
				if resource.string("ip_address") == masterIP && task.string("resourceCloudProject") == project {
					matched = true
				}
			}
		}
		if !matched {
			return nil, modelError("迁入 Master 不属于已关联的云项目")
		}
	}
	phase := "query"
	body := document{"masterIp": masterIP}
	if task.string("masterDispatch") == "" && order.string("historicalResourceOrder") != "true" {
		if s.provider.cloudRuntime.catalog.MasterSaveKey == "" {
			return nil, nil
		}
		phase = "register"
		host := edgeIP
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		body = document{"userid": actor, "masterIp": masterIP, "masterApi": strings.Replace(s.provider.cloudRuntime.catalog.MasterAPIPattern, "e4xip", host, 1), "status": "ok"}
		corp := order.string("enterpriseId")
		body["description"] = corp + "开租新建"
		if order.string("executor") == environmentResourceExecutor {
			body["enterprise"], body["securityArea"], body["description"] = corp, area, corp+area+"初始化创建"
		}
		// Once a write may have reached Runtime, recovery uses its original
		// read operation. An uncertain network response cannot duplicate a save.
		task["masterDispatch"] = "sent"
		task["execBody"] = body
	}
	attempt := uuid()
	task["status"], task["providerPhase"] = "running", "master-"+phase
	task["masterAttempt"], task["masterLeaseUntil"] = attempt, now.Add(hwcReportLease).Format(time.RFC3339Nano)
	task["lastUpdateTime"] = now.Format(timeFormat)
	if err := saveDocument(ctx, tx, resourceTaskFamily, task.string("taskId"), task); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &resourceMasterWork{app: app, order: id, task: task.string("taskId"), actor: actor, project: project, masterIP: masterIP,
		phase: phase, attempt: attempt, next: next, body: body}, nil
}

func resourceMasterTargets(tasks []document, initialized document, executor string) (masterIP, edgeIP, area string, err error) {
	ready := map[string]string{}
	for _, node := range initialized.objects("agentNodes") {
		if node.string("phase") == "ready" && node.string("nodeId") != "" && node.string("workId") != "" {
			ready[node.string("instanceId")] = node.string("address")
		}
	}
	for _, task := range tasks {
		if task.string("status") != "success" || task.string("providerPhase") != "provisioned" {
			continue
		}
		kind := task.string("taskType")
		exec, err := readResourceExecution(task)
		if err != nil {
			return "", "", "", err
		}
		for _, instance := range task.objects("resources") {
			ip, ipErr := netip.ParseAddr(instance.string("ip_address"))
			if ipErr != nil || ready[instance.string("id")] != ip.String() {
				continue
			}
			mode := fieldAlias(exec, "modeType", "e4Type")
			switch {
			case kind == "resouce_apply_Master" || (executor == environmentResourceExecutor && mode == "master"):
				if masterIP != "" && masterIP != ip.String() {
					return "", "", "", modelError("当前环境没有唯一的主 Master")
				}
				masterIP, area = ip.String(), exec.string("security_area")
			case kind == "resouce_apply_E4x" || (executor == environmentResourceExecutor && strings.HasPrefix(strings.ToLower(mode), "e4x")):
				if edgeIP != "" && edgeIP != ip.String() {
					return "", "", "", modelError("当前环境没有唯一的 E4X 入口")
				}
				edgeIP = ip.String()
			}
		}
	}
	return masterIP, edgeIP, area, nil
}

func (s service) saveResourceMasterResult(ctx context.Context, job *resourceMasterWork, provider document, requestErr error) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, err := findDocument(ctx, tx, resourceOrderFamily, job.order, "id", job.app, false)
	if err != nil {
		return err
	}
	task, err := findDocument(ctx, tx, resourceTaskFamily, job.task, "taskId", job.app, false)
	if err != nil {
		return err
	}
	paused := order.string("status") == "stop" && order.string("stopScope") == "scheduler" &&
		order.string("pausedPhase") == "requires-master-registration"
	if (order.string("status") != "running" && !paused) || order.string("providerPhase") != "requires-master-registration" ||
		task.string("masterAttempt") != job.attempt {
		return nil
	}
	delete(task, "masterAttempt")
	delete(task, "masterLeaseUntil")
	task["providerPhase"], task["lastUpdateTime"] = "master-unconfirmed", time.Now().Format(timeFormat)
	if requestErr == nil && job.phase == "register" {
		task["providerPhase"] = "master-registered"
	}
	if requestErr == nil && job.phase == "query" && resourceMasterIsReady(provider, job.masterIP) {
		task["status"], task["providerPhase"], task["endTime"] = "success", "master-confirmed", task["lastUpdateTime"]
		task["execResult"] = document{"masterIp": job.masterIP, "runningStatus": "ok"}
		order["providerPhase"], order["lastUpdateTime"] = job.next, task["lastUpdateTime"]
		if paused {
			order["pausedPhase"] = job.next
			delete(task, "pausedStatus")
			delete(task, "stopScope")
		}
	}
	if err := persistHWCResourceDeployment(ctx, tx, order, task); err != nil {
		return err
	}
	return tx.Commit()
}

func resourceMasterIsReady(provider document, expected string) bool {
	if rows := provider.objects("list"); len(rows) > 0 {
		confirmed := 0
		for _, row := range rows {
			if strings.EqualFold(row.string("runningStatus"), "ok") &&
				(row.string("masterIp") == expected || (len(rows) == 1 && row.string("masterIp") == "")) {
				confirmed++
			}
		}
		return confirmed == 1
	}
	return strings.EqualFold(provider.string("runningStatus"), "ok") &&
		(provider.string("masterIp") == "" || provider.string("masterIp") == expected)
}
