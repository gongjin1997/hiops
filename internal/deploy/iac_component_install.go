package deploy

import (
	"context"
	"database/sql"
	"hiops/internal/store"
	"net/netip"
	"regexp"
	"time"
)

const (
	IACInstallMinionExecutor = "native-install-minion"
	IACInstallMinionIDPrefix = "iac-minion-"
	iacInstallMinionExecutor = IACInstallMinionExecutor
	iacJobFamily             = "iac_job_t"
	iacSubJobFamily          = "iac_sub_job_t"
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
	ExpireModel    func(context.Context, *sql.Tx, IACInstallOrder, IACInstallTarget) error
	AuthorizeModel func(context.Context, *sql.Tx, string, string, string, string) (bool, error)
	AdmitModel     func(context.Context, *sql.Tx, IACInstallOrder, []IACInstallTarget) (IACInstallBinding, error)
	Observe        func(context.Context, *sql.Tx, IACInstallOrder, IACInstallTarget) (string, error)
}

// IACInstallRejection contains a caller-safe reason for a rejected native admission.
type IACInstallRejection string

func (e IACInstallRejection) Error() string { return string(e) }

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

func validInstallMinionIP(value string) bool {
	ip, err := netip.ParseAddr(value)
	return err == nil && ip.Is4() && ip.As4()[0] != 0 && !ip.IsMulticast() && value != "255.255.255.255"
}

func setIACLog(sub document, kind, text string) {
	now := time.Now().Format(timeFormat)
	logs, ok := sub["logs"].([]document)
	if !ok {
		logs = sub.objects("logs")
	}
	sub["logs"] = append(logs, document{"logType": kind, "logText": text, "createDate": now})
	sub["lastUpdatedDate"] = now
}

func recordIACInstallObservation(sub document, step string) error {
	sub["step"] = step
	switch step {
	case "check_minion":
		setIACLog(sub, "calling", "节点监督器已领取固定安装任务")
	case "minion_ok":
		setIACLog(sub, "minionReady", "已收到安装与启动回执，等待新进程心跳")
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

func updateIACJobAggregate(ctx context.Context, tx *sql.Tx, app, id string) error {
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT payload FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appid'=$3",
		iacJobFamily, id, app).Scan(&raw)
	if err != nil {
		return err
	}
	job, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT id,payload FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND payload->>'parentJobId'=$2 AND payload->>'appid'=$3 ORDER BY seq",
		iacSubJobFamily, id, app)
	if err != nil {
		return err
	}
	members, err := readDocuments(rows, "id")
	if err != nil {
		return err
	}
	state, counts, outputs := "running", map[string]int{}, document{}
	for _, sub := range members {
		status := sub.string("status")
		counts[status]++
		if output := objectField(sub, "outputs"); status == "success" && output != nil {
			for name, value := range output {
				outputs[name] = value
			}
		}
	}
	switch {
	case counts["fail"] > 0:
		state = "fail"
	case counts["timeout"] > 0:
		state = "timeout"
	case counts["unconfirmed"] > 0:
		state = "unconfirmed"
	case len(members) > 0 && counts["success"] == len(members):
		state = "success"
	case counts["stop"] > 0 && counts["stop"]+counts["success"] == len(members):
		state = "stop"
	}
	if job.string("executor") == iacInstallMinionExecutor {
		if counts["queued"]+counts["running"] > 0 {
			state = "running"
		} else if counts["unconfirmed"] > 0 {
			state = "unconfirmed"
		}
	}
	job["status"], job["outputs"], job["lastUpdatedDate"] = state, outputs, time.Now().Format(timeFormat)
	job["jobStatus"] = document{
		"totalNum":   len(members),
		"initNum":    counts["queued"],
		"runningNum": counts["running"],
		"successNum": counts["success"],
		"failNum":    counts["fail"],
	}
	return saveDocument(ctx, tx, iacJobFamily, id, job)
}
