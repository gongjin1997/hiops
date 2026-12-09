package deploy

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/store"
)

const stackUnifiedExecutor = "unified-exec"

func (s service) deployStack(r *http.Request, in document) (reply, error) {
	app, actor := appID(r), r.Header.Get("userid")
	stackID, commandName := in.string("stackId"), in.string("exceType")
	if app == "" || actor == "" || !validCloudComputeID(stackID) || strings.TrimSpace(commandName) == "" || len(commandName) > 255 {
		return reply{}, modelError("堆栈或操作名称无效")
	}
	ctx := r.Context()
	stack, err := s.readOwnedStack(ctx, app, stackID)
	if err != nil {
		return reply{}, err
	}

	// First check whether the stack's template defines a DB-configured stack ops command.
	var dbCmd *StackOpsCommand
	var dbChecks []StackOpsCheck
	{
		rtx, txErr := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if txErr == nil {
			_, opsCfg, cfgErr := ResolveStackOpsForStackTx(ctx, rtx, app, stackID)
			_ = rtx.Rollback()
			if cfgErr == nil {
				dbChecks = opsCfg.StatusChecks
				for i := range opsCfg.Commands {
					if opsCfg.Commands[i].CommandName == commandName {
						c := opsCfg.Commands[i]
						dbCmd = &c
						break
					}
				}
			}
		}
	}

	command, cmdErr := selectStackCommand(stack, commandName)
	if dbCmd == nil && cmdErr != nil {
		return reply{}, cmdErr
	}

	// Built-in or DB-configured status check.
	if command != nil && stackStatusCommand(stack, command) {
		if len(dbChecks) > 0 && s.stackCheckRunner != nil {
			return s.runDBStackStatusChecks(r, app, actor, stack, dbChecks)
		}
		switch in.string("pluginType") {
		case "", "saltstack", "go":
			return s.deployStackStatus(r, app, actor, stackID)
		default:
			return reply{}, modelError("内置堆栈检查类型无效")
		}
	}
	if command != nil && command.string("builtin") == catalogStatusBuiltin {
		return reply{}, modelError("内置检查没有原模型目录绑定")
	}

	// Configuration delivery routes through the unified model file transport (internal/exec).
	if command != nil && command.string("type") == "config" {
		return s.deployStackConfig(r, app, actor, stackID, commandName)
	}

	return s.deployStackCommandUnified(r, app, actor, stack, commandName, dbCmd, command)
}

func (s service) runDBStackStatusChecks(r *http.Request, app, actor string, stack document, checks []StackOpsCheck) (reply, error) {
	if s.stackCheckRunner == nil {
		return reply{}, modelError("当前环境未配置堆栈状态检查执行器")
	}
	stackID := stack.string("stackId")
	host := stack.string("hostName")
	address := stack.string("hostIp")
	results, verdict, err := s.stackCheckRunner(r.Context(), app, actor, stackID, host, address, checks)
	if err != nil {
		return reply{}, err
	}
	tx, err := s.lockWrites(r.Context())
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	if err := UpdateStackCheckResultTx(r.Context(), tx, app, stackID, verdict, results); err != nil {
		return reply{}, err
	}
	id := uuid()
	now := time.Now().Format(timeFormat)
	status := "fail"
	if verdict == "passed" {
		status = "success"
	}
	log := document{
		"logId": id, "stackId": stackID, "appId": app, "createBy": actor, "createDate": now,
		"hostName": host, "hostIp": address, "port": stack.string("port"), "exeType": catalogStatusName,
		"status": status, "serviceStatus": verdict, "executor": stackUnifiedExecutor,
		"execResult": []document{{"type": "check", "time": now, "text": verdict, "msg": verdict}},
	}
	if err := saveDocument(r.Context(), tx, stackLogFamily, id, log); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "stack.status.check", id)
	return reply{Code: "200", Fields: document{"jobId": id, "verdict": verdict, "results": results}}, nil
}

func (s service) deployStackCommandUnified(r *http.Request, app, actor string, stack document, commandName string, dbCmd *StackOpsCommand, legacyCmd document) (reply, error) {
	if s.stackCommandExec.Queue == nil {
		return reply{}, modelError("当前环境未启用统一堆栈命令执行通道")
	}
	host := stack.string("hostName")
	address := stack.string("hostIp")
	user := stack.string("runUser")
	if dbCmd != nil && strings.TrimSpace(dbCmd.ExecUser) != "" {
		user = strings.TrimSpace(dbCmd.ExecUser)
	}
	if !validCloudComputeID(host) || (user != "" && (!saltVariable.MatchString(user) || len(user) > 32)) {
		return reply{}, modelError("堆栈主机或执行用户无效")
	}
	if s.checkManagedTargets != nil {
		allowed, err := s.checkManagedTargets(r, []string{host})
		if err != nil {
			return reply{}, err
		}
		if !allowed {
			return reply{}, modelError("当前环境未授权执行此节点")
		}
	}
	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	stackID := stack.string("stackId")
	current, err := findDocument(ctx, tx, stackDataFamily, stackID, "stackId", app, false)
	if err != nil {
		return reply{}, err
	}
	active, err := stackOperationPending(ctx, tx, app, stackID)
	if err != nil {
		return reply{}, err
	}
	if active {
		return reply{}, modelError("当前堆栈仍有待确认或运行的操作")
	}

	var scriptID, fallbackContent string
	timeout := 300
	var params map[string]string
	if dbCmd != nil {
		scriptID = dbCmd.ScriptID
		if dbCmd.TimeoutSeconds > 0 {
			timeout = dbCmd.TimeoutSeconds
		}
		params = ResolveStackParamMappings(current, dbCmd.ParamMappings)
	} else if legacyCmd != nil {
		fallbackContent = legacyCmd.string("script")
	}
	resolvedID, scriptType, content, digest, err := resolveApprovedScriptTx(ctx, tx, app, scriptID, fallbackContent)
	if err != nil {
		return reply{}, err
	}

	jobID := uuid()
	req := StackCommandRequest{
		JobID:       jobID,
		App:         app,
		Actor:       actor,
		StackID:     stackID,
		CommandName: commandName,
		HostName:    host,
		Address:     address,
		ExecUser:    user,
		ScriptID:    resolvedID,
		ScriptType:  scriptType,
		Script:      content,
		Digest:      digest,
		Parameters:  params,
		TimeoutSec:  timeout,
		Request:     r,
	}
	receipt, err := s.stackCommandExec.Queue(ctx, tx, req)
	if err != nil {
		var rejected IACScriptRejection
		if errors.As(err, &rejected) {
			return reply{}, modelError(rejected.Error())
		}
		return reply{}, err
	}
	now := time.Now().Format(timeFormat)
	row := document{
		"logId": jobID, "stackId": stackID, "appId": app, "createBy": actor, "createDate": now,
		"hostName": host, "hostIp": address, "port": current["port"], "execUser": user,
		"exeType": commandName, "scriptId": resolvedID, "channel": string(receipt.Channel),
		"executor": stackUnifiedExecutor, "status": "running",
		"targetId": receipt.TargetID, "timeOut": timeout, "execResult": []document{},
	}
	addStackScriptLog(row, "start", "已通过统一执行通道("+string(receipt.Channel)+")派发堆栈命令")
	if err := saveDocument(ctx, tx, stackLogFamily, jobID, row); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "stack.deploy", jobID)
	return reply{Code: "200", Fields: document{"jobId": jobID, "channel": string(receipt.Channel), "targetId": receipt.TargetID}}, nil
}

func selectStackCommand(stack document, name string) (document, error) {
	var selected document
	for _, cmd := range stack.objects("command") {
		if cmd.string("name") == name {
			if selected != nil {
				return nil, modelError("堆栈命令名称不唯一")
			}
			selected = cmd
		}
	}
	if selected == nil {
		return nil, modelError("堆栈不存在指定操作")
	}
	if kind := selected.string("type"); kind != "script" && kind != "config" {
		return nil, modelError("堆栈操作仅支持登记脚本或配置分发")
	}
	return selected, nil
}

func (s service) readOwnedStack(ctx context.Context, app, id string) (document, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT payload FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3",
		stackDataFamily, id, app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, modelError("运维堆栈不存在或不可访问")
	}
	if err != nil {
		return nil, err
	}
	record, err := decodeDocument(raw)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, modelError("堆栈记录无效")
	}
	record["stackId"] = id
	return record, nil
}

func addStackScriptLog(row document, kind, value string) {
	logs, ok := row["execResult"].([]document)
	if !ok {
		logs = row.objects("execResult")
	}
	now := time.Now().Format(timeFormat)
	row["execResult"] = append(logs, document{"type": kind, "time": now, "text": value, "msg": value})
	row["lastUpdateTime"] = now
}

func (s service) refreshStackScript(ctx context.Context, app, stack, logID string) error {
	if s.stackCommandExec.State == nil {
		return nil
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var key string
	var raw []byte
	err = tx.QueryRowContext(ctx, "SELECT id, payload FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND payload->>'appId'=$2"+
		" AND payload->>'stackId'=$3 AND ($4='' OR id=$4) AND payload->>'executor'=$5 AND payload->>'status'='running' ORDER BY seq LIMIT 1",
		stackLogFamily, app, stack, logID, stackUnifiedExecutor).Scan(&key, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	row, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	st, err := s.stackCommandExec.State(ctx, tx, key, app)
	if err != nil {
		return err
	}
	switch st.Status {
	case "", "queued", "running":
		return nil
	case "success":
		row["status"] = "success"
		addStackScriptLog(row, "finish", st.Message)
	case "timeout":
		row["status"] = "timeout"
		addStackScriptLog(row, "TimeOut", st.Message)
	default:
		row["status"] = "fail"
		addStackScriptLog(row, "failLog", st.Message)
	}
	if st.Channel != "" {
		row["channel"] = string(st.Channel)
	}
	if st.ExitCode != nil {
		row["exitCode"] = *st.ExitCode
	}
	if err := saveDocument(ctx, tx, stackLogFamily, key, row); err != nil {
		return err
	}
	return tx.Commit()
}
