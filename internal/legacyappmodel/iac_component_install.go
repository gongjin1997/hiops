package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

const (
	IACInstallMinionExecutor = "native-install-minion"
	IACInstallMinionIDPrefix = "iac-minion-"
	iacInstallMinionExecutor = IACInstallMinionExecutor
)

var installMinionHostName = regexp.MustCompile(`^[A-Za-z0-9_.\-\x{4e00}-\x{9fa5}]+$`)

type IACInstallTarget struct {
	ID, Name, Address, AssetID string
}

type IACInstallOrder struct {
	Project, App, Actor, Agent, MasterIP, MasterBinding string
	Action, ModelJob, ModelTask                         string
	Deadline                                            time.Time
}

type IACInstallBinding struct {
	Master string
	Assets map[string]string
}

type IACInstallMinionBackend struct {
	Basement       ModelBasementBackend
	ExpireModel    func(context.Context, *sql.Tx, IACInstallOrder, IACInstallTarget) error
	AuthorizeModel func(context.Context, *sql.Tx, string, string, string, string) (bool, error)
	AdmitModel     func(context.Context, *sql.Tx, IACInstallOrder, []IACInstallTarget) (IACInstallBinding, error)
	Admit          func(*http.Request, *sql.Tx, IACInstallOrder, []IACInstallTarget) (IACInstallBinding, error)
	Observe        func(context.Context, *sql.Tx, IACInstallOrder, IACInstallTarget) (string, error)
}

// IACInstallRejection contains a caller-safe reason for a rejected native admission.
type IACInstallRejection string

func (e IACInstallRejection) Error() string { return string(e) }

func (s service) createIACInstallMinion(r *http.Request, in document, app, actor string) (reply, error) {
	project := r.PathValue("project")
	if project == "" || project != s.ingressProject || app != s.ingressAppID {
		return reply{}, modelError("当前环境应用无权创建节点安装")
	}
	if s.iacInstallMinion.Admit == nil || s.iacInstallMinion.Observe == nil {
		return reply{}, modelError("当前环境未配置受管节点安装")
	}
	order, targets, timeout, err := readIACInstallMinion(in)
	if err != nil {
		return reply{}, err
	}
	order.Project, order.App, order.Actor = project, app, actor

	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	var created time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&created); err != nil {
		return reply{}, err
	}
	order.Deadline = created.Add(time.Duration(timeout) * time.Second)
	binding, err := s.iacInstallMinion.Admit(r, tx, order, targets)
	var rejected IACInstallRejection
	if errors.As(err, &rejected) {
		return reply{}, modelError(rejected)
	}
	if err != nil {
		return reply{}, err
	}
	id, now := uuid(), created.Local().Format(timeFormat)
	if err := saveIACInstallJobs(ctx, tx, id, now, timeout, order, targets, binding); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "iac.job.create", id)
	return reply{Code: "200", Data: document{"jobId": id}}, nil
}

func saveIACInstallJobs(ctx context.Context, tx *sql.Tx, id, now string, timeout int, order IACInstallOrder, targets []IACInstallTarget, binding IACInstallBinding) error {
	app, project, actor := order.App, order.Project, order.Actor
	parent := document{"id": id, "appid": app, "project": project, "createdBy": actor, "type": "installMinion", "agent": order.Agent,
		"executor": iacInstallMinionExecutor, "status": "running", "timeout": timeout, "deadline": order.Deadline.UTC().Format(time.RFC3339Nano),
		"masterIp": order.MasterIP, "masterBinding": binding.Master, "outputs": document{}, "createdDate": now, "lastUpdatedDate": now,
		"jobStatus": document{"totalNum": len(targets), "runningNum": len(targets), "initNum": 0, "successNum": 0, "failNum": 0}}
	if order.ModelJob != "" {
		parent["modelJob"], parent["modelTask"], parent["modelAction"] = order.ModelJob, order.ModelTask, order.Action
	}
	if err := saveDocument(ctx, tx, iacJobFamily, id, parent); err != nil {
		return err
	}
	for _, target := range targets {
		sub := document{"id": target.ID, "parentJobId": id, "appid": app, "project": project, "type": "installMinion",
			"host": target.Name, "hostIp": target.Address, "assetId": binding.Assets[target.ID], "status": "running",
			"step": "queued", "createdDate": now, "lastUpdatedDate": now}
		setIACLog(sub, "installMinion", "已受理受管节点安装，等待本地节点监督器领取")
		if err := saveDocument(ctx, tx, iacSubJobFamily, target.ID, sub); err != nil {
			return err
		}
	}
	return nil
}

func readIACInstallMinion(in document) (IACInstallOrder, []IACInstallTarget, int, error) {
	agent, user := in.string("agent"), in.string("execUser")
	if agent != "saltstack" && agent != "go" || !saltVariable.MatchString(user) || len(user) > 64 {
		return IACInstallOrder{}, nil, 0, modelError("节点安装组件的 Agent 或执行用户无效")
	}
	master := in.string("masterIp")
	if !validInstallMinionIP(master) {
		return IACInstallOrder{}, nil, 0, modelError("masterIp 格式无效")
	}
	timeout, err := readIACComponentTimeout(in)
	if err != nil {
		return IACInstallOrder{}, nil, 0, err
	}
	items, ok := in["hosts"].([]any)
	if !ok || len(items) == 0 || len(items) > 100 {
		return IACInstallOrder{}, nil, 0, modelError("节点安装需要有效目标主机列表")
	}
	targets := make([]IACInstallTarget, 0, len(items))
	names, addresses := make(map[string]bool, len(items)), make(map[string]bool, len(items))
	for _, item := range items {
		host, ok := item.(map[string]any)
		name, nameOK := host["name"].(string)
		address, addressOK := host["ip"].(string)
		if !ok || !nameOK || !addressOK || len(name) > 253 || !installMinionHostName.MatchString(name) ||
			!validInstallMinionIP(address) || names[name] || addresses[address] {
			return IACInstallOrder{}, nil, 0, modelError("目标主机名称或地址无效或重复")
		}
		// The legacy pwd field is deliberately excluded from the native task.
		targets = append(targets, IACInstallTarget{ID: IACInstallMinionIDPrefix + uuid(), Name: name, Address: address})
		names[name], addresses[address] = true, true
	}
	return IACInstallOrder{Agent: agent, MasterIP: master}, targets, timeout, nil
}

func validInstallMinionIP(value string) bool {
	ip, err := netip.ParseAddr(value)
	return err == nil && ip.Is4() && ip.As4()[0] != 0 && !ip.IsMulticast() && value != "255.255.255.255"
}

func (s service) refreshIACInstallMinion(ctx context.Context, project, app, id string) error {
	if project == "" || app == "" || s.iacInstallMinion.Observe == nil || strings.HasPrefix(id, modelInstallJobPrefix) {
		return nil
	}
	var active bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc p
 WHERE p.family=$1 AND p.id=$2 AND p.payload->>'project'=$3 AND p.payload->>'appid'=$4 AND p.payload->>'executor'=$5
 AND EXISTS(SELECT 1 FROM liveops_deployment_doc c WHERE c.family=$6 AND c.payload->>'parentJobId'=p.id
 AND c.payload->>'project'=$3 AND c.payload->>'appid'=$4 AND c.payload->>'status'='running'))`,
		iacJobFamily, id, project, app, iacInstallMinionExecutor, iacSubJobFamily).Scan(&active)
	if err != nil || !active {
		return err
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2
 AND payload->>'project'=$3 AND payload->>'appid'=$4 AND payload->>'executor'=$5`,
		iacJobFamily, id, project, app, iacInstallMinionExecutor).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	job, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	deadline, err := time.Parse(time.RFC3339Nano, job.string("deadline"))
	if err != nil {
		return modelError("节点安装任务截止时间记录无效")
	}
	order := IACInstallOrder{Project: project, App: app, Actor: job.string("createdBy"), MasterIP: job.string("masterIp"),
		MasterBinding: job.string("masterBinding"), Deadline: deadline}
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc WHERE family=$1
 AND payload->>'parentJobId'=$2 AND payload->>'project'=$3 AND payload->>'appid'=$4
 AND payload->>'status'='running' ORDER BY seq`, iacSubJobFamily, id, project, app)
	if err != nil {
		return err
	}
	subs, err := readDocuments(rows, "id")
	if err != nil {
		return err
	}
	changed := false
	for _, sub := range subs {
		target := IACInstallTarget{ID: sub.string("id"), Name: sub.string("host"), Address: sub.string("hostIp"), AssetID: sub.string("assetId")}
		step, err := s.iacInstallMinion.Observe(ctx, tx, order, target)
		if err != nil {
			return err
		}
		if step == sub.string("step") {
			continue
		}
		if err := recordIACInstallObservation(sub, step); err != nil {
			return err
		}
		if err := saveDocument(ctx, tx, iacSubJobFamily, target.ID, sub); err != nil {
			return err
		}
		changed = true
	}
	if changed {
		return aggregateIACJob(ctx, tx, app, id)
	}
	return nil
}

func recordIACInstallObservation(sub document, step string) error {
	sub["step"] = step
	switch step {
	case "check_minion":
		setIACLog(sub, "calling", "节点监督器已领取固定安装任务")
	case "minion_ok":
		setIACLog(sub, "pingE4x", "已收到安装与启动回执，等待新进程心跳")
	case "minion_reported":
		sub["status"] = "success"
		setIACLog(sub, "saveMinionOk", "已验证安装、启动和心跳，本应用主机状态已上报")
	case "failed":
		sub["status"] = "fail"
		setIACLog(sub, "installMinionFail", "节点监督器未完成安装，或当前安装回执不匹配")
	case "invalid_binding":
		sub["status"] = "fail"
		setIACLog(sub, "reportMinionFail", "节点、主控登记、资产或环境授权已变更")
	case "timeout":
		sub["status"] = "fail"
		setIACLog(sub, "timeout", "节点安装、启动或心跳确认超时")
	default:
		return modelError("无法识别节点安装确认状态")
	}
	return nil
}
