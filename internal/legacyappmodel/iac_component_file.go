package legacyappmodel

import (
	"context"
	"maps"
	"net/http"
	"strconv"
	"time"
)

const IACFileExecutor = "native-iac-file"

func (s service) createIACFile(r *http.Request, in document) (reply, error) {
	env, app, actor := r.PathValue("project"), appID(r), r.Header.Get("userid")
	hosts, err := readIACHosts(in["hosts"])
	if err != nil {
		return reply{}, err
	}
	timeout, err := readIACComponentTimeout(in)
	if err != nil {
		return reply{}, err
	}
	agent := in.string("agent")
	if agent != "saltstack" && agent != "go" {
		return reply{}, modelError("IaC 文件组件的节点类型无效")
	}
	key := iacFileKey(env, app, in.string("execUser"), in.string("sourceType"), in.string("filePath"), in.string("targetPath"))
	rule, ok := s.iacAgent.Files[key]
	if !ok || rule.Source == stackConfigSource || s.iacAgent.Nodes == nil || s.iacAgent.QueueFile == nil {
		return reply{}, modelError("当前环境未登记这组文件来源、目标和执行用户")
	}
	ctx := r.Context()
	useSalt := false
	before, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return reply{}, err
	}
	bindings, err := s.iacAgent.Nodes(ctx, before, env, app, actor, hosts)
	if err == nil && len(bindings) != len(hosts) && agent == "saltstack" && s.iacAgent.SaltNodes != nil && s.iacAgent.QueueSaltFile != nil {
		bindings, err = s.iacAgent.SaltNodes(ctx, before, env, app, actor, hosts)
		if err == nil && len(bindings) == len(hosts) {
			useSalt = true
		}
	}
	_ = before.Rollback()
	if err != nil {
		return reply{}, err
	}
	if len(bindings) != len(hosts) {
		return reply{}, modelError("节点、最近心跳或环境部署授权无效")
	}
	readCtx, cancel := context.WithTimeout(ctx, min(5*time.Minute, time.Duration(timeout)*time.Second))
	defer cancel()
	source, length, err := s.openIACFile(readCtx, rule)
	if err != nil {
		return reply{}, err
	}
	defer source.Close()

	// Only the private temporary table exists while bytes arrive. Acquire the
	// authorization and model locks after checksum verification.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	if err := StageVerifiedIACFile(readCtx, tx, source, length, rule.SHA256); err != nil {
		return reply{}, err
	}
	if err := lockModelWrites(ctx, tx); err != nil {
		return reply{}, err
	}
	resolveNodes := s.iacAgent.Nodes
	queueFile := s.iacAgent.QueueFile
	if useSalt {
		resolveNodes = s.iacAgent.SaltNodes
		queueFile = s.iacAgent.QueueSaltFile
	}
	current, err := resolveNodes(ctx, tx, env, app, actor, hosts)
	if err != nil {
		return reply{}, err
	}
	if !maps.Equal(current, bindings) {
		return reply{}, modelError("受理期间节点身份或环境部署授权已变更")
	}
	id := uuid()
	mode, _ := strconv.ParseUint(rule.Mode, 8, 32)
	batch := IACAgentBatch{ID: id, Environment: env, App: app, Actor: actor, Hosts: hosts, Nodes: current, Timeout: timeout}
	plan := IACFileHandoff{IACAgentBatch: batch, Target: rule.target(), User: rule.User, SHA256: rule.SHA256, Mode: uint32(mode)}
	leases, err := queueFile(r, tx, plan)
	if err != nil {
		return reply{}, err
	}
	if len(leases) != len(hosts) {
		return reply{}, modelError("当前账号未获文件分发授权")
	}
	now := time.Now().Format(timeFormat)
	parent := document{"id": id, "appid": app, "project": env, "type": "file", "executor": IACFileExecutor, "createdBy": actor, "createdDate": now, "lastUpdatedDate": now, "status": "running", "timeout": timeout, "outputs": document{}, "fileRegistration": key, "fileBinding": rule.fingerprint(), "fileTarget": plan.Target, "fileUser": rule.User, "fileMode": rule.Mode, "fileSHA256": rule.SHA256, "sourceType": rule.Source}
	if err := saveDocument(ctx, tx, iacJobFamily, id, parent); err != nil {
		return reply{}, err
	}
	for _, host := range hosts {
		jid := leases[host]
		if jid == "" {
			return reply{}, modelError("节点分发队列未建立")
		}
		sub := document{"id": uuid(), "parentJobId": id, "appid": app, "project": env, "type": "file", "host": host, "jid": jid, "fileJid": jid, "status": "queued", "phase": "file", "createdDate": now}
		setIACLog(sub, "downloadFile", "已核验登记来源和 SHA-256，等待节点领取")
		if err := saveDocument(ctx, tx, iacSubJobFamily, sub.string("id"), sub); err != nil {
			return reply{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "iac.job.create", id)
	return reply{Code: "200", Data: document{"jobId": id}}, nil
}

func refreshIACFile(job, sub document, receipt []byte) {
	res, err := decodeDocument(receipt)
	if err != nil || res["success"] != true || res.string("sha256") != job.string("fileSHA256") || res.string("message") != job.string("fileTarget") || res.string("fileUser") != job.string("fileUser") || res.string("fileMode") != job.string("fileMode") || res["ownerPrimaryGroup"] != true {
		sub["status"] = "fail"
		setIACLog(sub, "end", "节点回执未确认登记的目标、摘要、属主及权限")
	} else {
		sub["status"], sub["fileStatus"] = "success", "success"
		sub["fileReceipt"] = document{"sha256": res["sha256"], "targetPath": res["message"], "execUser": res["fileUser"], "mode": job["fileMode"], "ownerPrimaryGroup": true}
		setIACLog(sub, "fileChown", "节点已确认文件摘要、属主、主组与权限")
	}
}
