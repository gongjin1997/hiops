package legacyappmodel

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const iacSaltExecutor = "salt-script"

var saltVariable = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")

func (s service) createIACJob(r *http.Request, in document) (reply, error) {
	app, actor := appID(r), r.Header.Get("userid")
	if app == "" || actor == "" || in.string("appid") != app {
		return reply{}, modelError("当前应用无权创建该 IaC 作业")
	}
	if in.string("type") == "installMinion" {
		return s.createIACInstallMinion(r, in, app, actor)
	}
	if in.string("type") == "file" {
		return s.createIACFile(r, in)
	}
	if in.string("type") != "script" {
		return reply{}, modelError("IaC 组件类型无效")
	}
	key, err := nativeScriptRetryKey(r, in)
	if err != nil {
		return reply{}, err
	}
	if key.id != "" && s.db != nil {
		tx, err := s.db.BeginTx(r.Context(), nil)
		if err != nil {
			return reply{}, err
		}
		result, found, err := s.replayNativeScript(r.Context(), tx, r, key)
		_ = tx.Rollback()
		if found || err != nil {
			return result, err
		}
	}
	if s.useNativeIACScript(r, in) {
		return s.createNativeIACScript(r, in, key)
	}
	user, agent, script := in.string("execUser"), in.string("agent"), in.string("script")
	if !saltVariable.MatchString(user) || agent != "saltstack" || strings.TrimSpace(script) == "" ||
		len(script) > 128<<10 || strings.ContainsRune(script, 0) {
		return reply{}, modelError("IaC 执行用户、Agent 或脚本无效")
	}
	timeout, err := readIACComponentTimeout(in)
	if err != nil {
		return reply{}, err
	}
	hosts, err := readIACHosts(in["hosts"])
	if err != nil {
		return reply{}, err
	}
	cloud := s.provider.iacScriptCloud(r.PathValue("project"), app)
	if r.PathValue("project") == "" || s.checkManagedTargets == nil || cloud == nil || !cloud.saltDirectoryReady() {
		return reply{}, modelError("未配置 Salt 主控登录及脚本共享目录")
	}
	approved, err := cloud.registeredSaltCommand(r, user, script)
	if err != nil {
		return reply{}, err
	}
	bindings, err := bindIACScriptOutputs(in["outputs"], hosts, approved.Outputs)
	if err != nil {
		return reply{}, err
	}
	allowed, err := s.checkManagedTargets(r, hosts)
	if err != nil {
		return reply{}, err
	}
	if !allowed {
		return reply{}, modelError("当前环境未授权执行这些节点")
	}
	ctx := r.Context()
	ping, err := cloud.saltMasterOperation(ctx, agent, document{"client": "local", "fun": "test.ping", "type": agent, "tgt": hosts})
	if err != nil {
		return reply{}, err
	}
	status := ping.objects("return")
	if len(status) != 1 {
		return reply{}, modelError("原 IaC 提供方的主机检测格式无效")
	}
	for _, host := range hosts {
		if status[0][host] != true {
			return reply{}, modelError("部分授权节点无法接通")
		}
	}
	allowed, err = s.checkManagedTargets(r, hosts)
	if err != nil {
		return reply{}, err
	}
	if !allowed {
		return reply{}, modelError("节点或环境授权已变更")
	}
	root, err := os.OpenRoot(cloud.catalog.SaltScriptRoot)
	if err != nil {
		return reply{}, modelError("Salt 主控脚本目录不可用")
	}
	defer root.Close()
	id, created := uuid(), time.Now()
	now := created.Format(timeFormat)
	parent := document{"id": id, "appid": app, "project": r.PathValue("project"), "type": "script", "agent": agent, "executor": iacSaltExecutor, "createdBy": actor,
		"createdDate": now, "lastUpdatedDate": now, "status": "running", "timeout": timeout, "outputs": document{},
		"execUser": user, "scriptDeadline": workerTimestamp(created.Add(time.Duration(timeout) * time.Second)),
		"scriptRoot": filepath.Clean(cloud.catalog.SaltScriptRoot), "scriptGateway": cloud.iacScriptGateway(), "scriptSHA256": approved.SHA256,
		"scriptOutputsSHA256": iacScriptRegistrationOutputs(approved.Outputs), "scriptHosts": hosts, "scriptStrongBinding": s.bindIACScriptNodes != nil}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	nodes, err := s.iacScriptNodes(ctx, tx, parent, hosts)
	if err != nil {
		return reply{}, err
	}
	if len(nodes) != len(hosts) {
		return reply{}, modelError("IaC 节点当前不可用或授权已变更")
	}
	jobs := make([]document, 0, len(hosts))
	stages := make([]*iacPreAdmissionFile, 0, len(hosts))
	committed := false
	finishStages := func() {
		if len(stages) != 0 {
			// A failed COMMIT can mean the response was lost. Release the
			// transaction before checking each published child's ownership.
			_ = tx.Rollback()
			s.finishIACScriptStages(ctx, parent, stages, committed)
			stages = nil
		}
	}
	defer finishStages()
	for _, host := range hosts {
		if nodes[host] == "" {
			return reply{}, modelError("IaC 节点当前不可用或授权已变更")
		}
		sub := uuid()
		filename := "liveops-" + sub + ".sh"
		outputs := bindings[host]
		stagedScript := compileIACScriptOutputs(approved.Content, sub, outputs)
		record := iacPreAdmissionIntentRecord{sub, filename, iacScriptDigest(stagedScript)}
		stage, err := beginIACStageKind(root, parent.string("project"), app, record, iacStageJobScript)
		if err != nil {
			return reply{}, modelError("无法准备 Salt 主控脚本暂存目录")
		}
		stages = append(stages, stage)
		identity, err := publishIACScriptStage(stage, stagedScript)
		if err != nil {
			return reply{}, err
		}
		job := document{"id": sub, "appid": app, "parentJobId": id, "type": "script",
			"host": host, "status": "queued", "agent": agent, "scriptFile": filename, "project": parent["project"],
			"scriptIdentity": identity, "scriptStageSHA256": record.SHA, "scriptNodeBinding": nodes[host], "scriptCleanup": "pending",
			"logs": []document{}, "createdDate": now, "lastUpdatedDate": now}
		if len(outputs) > 0 {
			job[iacScriptOutputBindings] = outputs
		}
		jobs = append(jobs, job)
	}
	if err := saveDocument(ctx, tx, iacJobFamily, id, parent); err != nil {
		return reply{}, err
	}
	for _, sub := range jobs {
		if err := saveDocument(ctx, tx, iacSubJobFamily, sub.string("id"), sub); err != nil {
			return reply{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	committed = true
	finishStages()

	for _, sub := range jobs {
		if ctx.Err() != nil {
			break
		}
		// The job has been accepted. A transient local or login failure is
		// reconciled from the durable state by the worker.
		_ = s.dispatchIACScript(ctx, cloud, parent, sub)
	}
	s.record(r, "iac.job.create", id)
	return reply{Code: "200", Data: document{"jobId": id}}, nil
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

func (s service) persistIACSubJob(ctx context.Context, parent, sub document, prior string) error {
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	tx, err := s.lockWrites(persist)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	app := parent.string("appid")
	appWhere := "AND payload->>'appid'=$3"
	var status, jid, phase string
	err = tx.QueryRowContext(persist, "SELECT payload->>'status',coalesce(payload->>'jid',''),coalesce(payload->>'phase','')"+
		" FROM liveops_deployment_doc WHERE family=$1 AND id=$2 "+appWhere+" AND payload->>'parentJobId'=$4",
		iacSubJobFamily, sub.string("id"), app, parent.string("id")).Scan(&status, &jid, &phase)
	if err != nil {
		return err
	}
	if status != prior || prior == "running" && (jid != sub.string("jid") || phase != sub.string("phase")) {
		return nil
	}
	if err := saveDocument(persist, tx, iacSubJobFamily, sub.string("id"), sub); err != nil {
		return err
	}
	return aggregateIACJob(persist, tx, app, parent.string("id"))
}

func aggregateIACJob(ctx context.Context, tx *sql.Tx, app, id string) error {
	if err := updateIACJobAggregate(ctx, tx, app, id); err != nil {
		return err
	}
	return tx.Commit()
}

func updateIACJobAggregate(ctx context.Context, tx *sql.Tx, app, id string) error {
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appid'=$3",
		iacJobFamily, id, app).Scan(&raw)
	if err != nil {
		return err
	}
	job, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'parentJobId'=$2 AND payload->>'appid'=$3 ORDER BY seq",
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
	if executor := job.string("executor"); executor == managedIACPackageExecutor || executor == IACFileExecutor || executor == NativeIACScriptExecutor || executor == iacInstallMinionExecutor || executor == iacSaltExecutor && job.string("scriptDeadline") != "" {
		inProgress := counts["queued"] + counts["running"] + counts["dispatching"] + counts["script-dispatch"] + counts[iacPackageFileReady]
		if inProgress > 0 {
			state = "running"
		} else if counts["unconfirmed"] > 0 {
			state = "unconfirmed"
		}
	}
	if err := completeIACPackageHosts(ctx, tx, job, members); err != nil {
		return err
	}
	job["status"], job["outputs"], job["lastUpdatedDate"] = state, outputs, time.Now().Format(timeFormat)
	job["jobStatus"] = document{"totalNum": len(members), "initNum": counts["dispatching"] + counts["queued"], "runningNum": counts["running"] + counts[iacPackageFileReady] + counts["script-dispatch"],
		"successNum": counts["success"], "failNum": counts["fail"]}
	if err := saveDocument(ctx, tx, iacJobFamily, id, job); err != nil {
		return err
	}
	if isIACPackageExecutor(job.string("executor")) {
		if err := saveIACPackageDeploymentView(ctx, tx, app, job, members); err != nil {
			return err
		}
	}
	return nil
}
