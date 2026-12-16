package stack

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
)

const stackUnifiedExecutor = "unified-exec"

func (s Service) deployStack(r *http.Request, in contract.Document) (contract.Reply, error) {
	app, actor := contract.AppID(r), r.Header.Get("userid")
	stackID, commandName := in.String("stackId"), in.String("exceType")
	if app == "" || actor == "" || !contract.ValidCloudComputeID(stackID) || strings.TrimSpace(commandName) == "" || len(commandName) > 255 {
		return contract.Reply{}, contract.ModelError("堆栈或操作名称无效")
	}
	ctx := r.Context()
	stack, err := s.readOwnedStack(ctx, app, stackID)
	if err != nil {
		return contract.Reply{}, err
	}

	// First check whether the stack's template defines a DB-configured stack ops command.
	var dbCmd *contract.StackOpsCommand
	var dbChecks []contract.StackOpsCheck
	rtx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return contract.Reply{}, err
	}
	_, opsCfg, cfgErr := ResolveStackOpsForStackTx(ctx, rtx, app, stackID)
	_ = rtx.Rollback()
	if cfgErr == nil {
		dbChecks = opsCfg.StatusChecks
		for i := range opsCfg.Commands {
			if opsCfg.Commands[i].CommandName == commandName {
				dbCmd = &opsCfg.Commands[i]
				break
			}
		}
	}

	command, cmdErr := selectStackCommand(stack, commandName)
	if dbCmd == nil && cmdErr != nil {
		return contract.Reply{}, cmdErr
	}

	// Built-in or DB-configured status check.
	if command != nil && stackStatusCommand(stack, command) {
		if cfgErr != nil {
			return contract.Reply{}, contract.ModelError("无法核实堆栈成员归属")
		}
		scope := CheckScope{FromCatalog: true, Request: r, Env: s.ParameterEnvironment, App: app, ID: stackID, Actor: actor, Confirm: in.String("confirmEnvironment")}
		if len(dbChecks) > 0 {
			if s.StackCheckRunner == nil || opsCfg.TemplateVersion == "" {
				return contract.Reply{}, contract.ModelError("堆栈检查版本未确认")
			}
			return s.runDBStackStatusChecks(r, scope)
		}
		switch in.String("pluginType") {
		case "", "saltstack", "go":
			return s.deployStackStatus(r, app, actor, stackID, scope)
		default:
			return contract.Reply{}, contract.ModelError("内置堆栈检查类型无效")
		}
	}
	if command != nil && command.String("builtin") == CatalogStatusBuiltin {
		return contract.Reply{}, contract.ModelError("内置检查没有原模型目录绑定")
	}

	// Configuration delivery routes through the unified model file transport (internal/exec).
	if command != nil && command.String("type") == "config" {
		return s.DeployStackConfig(r, app, actor, stackID, commandName)
	}

	return s.deployStackCommandUnified(r, app, actor, stack, commandName, dbCmd, command)
}

func (s Service) runDBStackStatusChecks(r *http.Request, scope CheckScope) (contract.Reply, error) {
	b, err := scope.Start(r.Context(), s.DB, "", nil)
	if err != nil {
		return contract.Reply{}, contract.ModelError("请核对成员绑定、环境确认和检查权限")
	}
	results, _, runErr := s.StackCheckRunner(b.Context(r.Context()), b.App, b.Actor, b.ID, b.Doc.String("hostName"), b.Doc.String("hostIp"), b.Config.StatusChecks)
	if err = b.Finish(r.Context(), s.DB, results, runErr); err != nil {
		return contract.Reply{}, contract.ModelError("检查未完成或已有更新，请重新读取")
	}
	id := contract.UUID()
	status := "fail"
	if b.State.Verdict == "passed" {
		status = "success"
	}
	log := contract.Document{"logId": id, "stackId": b.ID, "appId": b.App, "createBy": b.Actor, "createDate": time.Now().Format(contract.TimeFormat),
		"hostName": b.Doc.String("hostName"), "port": b.Doc.String("port"), "exeType": CatalogStatusName, "status": status,
		"serviceStatus": b.State.Verdict, "executor": stackUnifiedExecutor, "checkSequence": b.State.Sequence,
		"execResult": []contract.Document{{"type": "check", "time": b.State.Finished, "text": b.State.Verdict, "msg": b.State.Verdict}}}
	tx, err := s.LockWrites(r.Context())
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	if err = contract.SaveDocument(r.Context(), tx, contract.StackLogFamily, id, log); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "stack.status.check", id)
	return contract.Reply{Code: "200", Fields: contract.Document{"jobId": id, "verdict": b.State.Verdict, "results": b.State.Results, "checkSequence": b.State.Sequence}}, nil
}

func (s Service) deployStackCommandUnified(r *http.Request, app, actor string, stack contract.Document, commandName string, dbCmd *contract.StackOpsCommand, legacyCmd contract.Document) (contract.Reply, error) {
	if s.StackCommandExec.Queue == nil {
		return contract.Reply{}, contract.ModelError("当前环境未启用统一堆栈命令执行通道")
	}
	host := stack.String("hostName")
	address := stack.String("hostIp")
	user := stack.String("runUser")
	if dbCmd != nil && strings.TrimSpace(dbCmd.ExecUser) != "" {
		user = strings.TrimSpace(dbCmd.ExecUser)
	}
	if !contract.ValidCloudComputeID(host) || (user != "" && (!contract.SaltVariableRegex.MatchString(user) || len(user) > 32)) {
		return contract.Reply{}, contract.ModelError("堆栈主机或执行用户无效")
	}
	if s.CheckManagedTargets != nil {
		allowed, err := s.CheckManagedTargets(r, []string{host})
		if err != nil {
			return contract.Reply{}, err
		}
		if !allowed {
			return contract.Reply{}, contract.ModelError("当前环境未授权执行此节点")
		}
	}
	ctx := r.Context()
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	stackID := stack.String("stackId")
	current, err := contract.FindDocument(ctx, tx, contract.StackDataFamily, stackID, "stackId", app, false)
	if err != nil {
		return contract.Reply{}, err
	}
	active, err := stackOperationPending(ctx, tx, app, stackID)
	if err != nil {
		return contract.Reply{}, err
	}
	if active {
		return contract.Reply{}, contract.ModelError("当前堆栈仍有待确认或运行的操作")
	}

	var scriptID, fallbackContent string
	timeout := 300
	var params map[string]string
	if dbCmd != nil {
		tpl, version, e := stackTemplateIdentity(ctx, tx, s.ParameterEnvironment, app, current)
		if e != nil || tpl != dbCmd.TemplateID || version != dbCmd.TemplateVersion || version == "" ||
			current.String("hostName") != host || current.String("hostIp") != address || current.String("groupId") != stack.String("groupId") ||
			current.String("runUser") != stack.String("runUser") || current.String("port") != stack.String("port") ||
			(s.ParameterEnvironment != "" && !sameScope(current, s.ParameterEnvironment, app)) {
			return contract.Reply{}, contract.ModelError("运维成员或模板版本已变化，请重新读取")
		}
		if err = pinLegacyVersion(ctx, tx, s.ParameterEnvironment, app, tpl, version); err != nil {
			return contract.Reply{}, err
		}
		if err = LockStackCommand(ctx, tx, app, *dbCmd); err != nil {
			return contract.Reply{}, contract.ModelError("运维命令配置已变化，请重新读取")
		}
		scriptID = dbCmd.ScriptID
		if dbCmd.TimeoutSeconds > 0 {
			timeout = dbCmd.TimeoutSeconds
		}
		params = ResolveStackParamMappings(current, dbCmd.ParamMappings)
	} else if legacyCmd != nil {
		fallbackContent = legacyCmd.String("script")
	}
	resolvedID, scriptType, content, digest, err := resolveApprovedScriptTx(ctx, tx, app, scriptID, fallbackContent)
	if err != nil {
		return contract.Reply{}, err
	}

	jobID := contract.UUID()
	req := contract.StackCommandRequest{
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
	receipt, err := s.StackCommandExec.Queue(ctx, tx, req)
	if err != nil {
		var rejected contract.IACScriptRejection
		if errors.As(err, &rejected) {
			return contract.Reply{}, contract.ModelError(rejected.Error())
		}
		return contract.Reply{}, err
	}
	now := time.Now().Format(contract.TimeFormat)
	row := contract.Document{
		"logId": jobID, "stackId": stackID, "appId": app, "createBy": actor, "createDate": now,
		"hostName": host, "hostIp": address, "port": current["port"], "execUser": user,
		"exeType": commandName, "scriptId": resolvedID, "channel": string(receipt.Channel),
		"executor": stackUnifiedExecutor, "status": "running",
		"targetId": receipt.TargetID, "timeOut": timeout, "execResult": []contract.Document{},
	}
	addStackScriptLog(row, "start", "已通过统一执行通道("+string(receipt.Channel)+")派发堆栈命令")
	if err := contract.SaveDocument(ctx, tx, contract.StackLogFamily, jobID, row); err != nil {
		return contract.Reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "stack.deploy", jobID)
	return contract.Reply{Code: "200", Fields: contract.Document{"jobId": jobID, "channel": string(receipt.Channel), "targetId": receipt.TargetID}}, nil
}

func selectStackCommand(stack contract.Document, name string) (contract.Document, error) {
	var selected contract.Document
	for _, cmd := range stack.Objects("command") {
		if cmd.String("name") == name {
			if selected != nil {
				return nil, contract.ModelError("堆栈命令名称不唯一")
			}
			selected = cmd
		}
	}
	if selected == nil {
		return nil, contract.ModelError("堆栈不存在指定操作")
	}
	if kind := selected.String("type"); kind != "script" && kind != "config" {
		return nil, contract.ModelError("堆栈操作仅支持登记脚本或配置分发")
	}
	return selected, nil
}

func (s Service) readOwnedStack(ctx context.Context, app, id string) (contract.Document, error) {
	var raw []byte
	err := s.DB.QueryRowContext(ctx, "SELECT payload FROM deploy_stack_entries WHERE id=$1 AND payload->>'appId'=$2",
		id, app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.ModelError("运维堆栈不存在或不可访问")
	}
	if err != nil {
		return nil, err
	}
	record, err := contract.DecodeDocument(raw)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, contract.ModelError("堆栈记录无效")
	}
	record["stackId"] = id
	return record, nil
}

func addStackScriptLog(row contract.Document, kind, value string) {
	logs, ok := row["execResult"].([]contract.Document)
	if !ok {
		logs = row.Objects("execResult")
	}
	now := time.Now().Format(contract.TimeFormat)
	row["execResult"] = append(logs, contract.Document{"type": kind, "time": now, "text": value, "msg": value})
	row["lastUpdateTime"] = now
}

func (s Service) RefreshStackScript(ctx context.Context, app, stack, logID string) error {
	if s.StackCommandExec.State == nil {
		return nil
	}
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var key string
	var raw []byte
	err = tx.QueryRowContext(ctx, "SELECT id, payload FROM deploy_stack_logs WHERE family=$1 AND payload->>'appId'=$2"+
		" AND payload->>'stackId'=$3 AND ($4='' OR id=$4) AND payload->>'executor'=$5 AND payload->>'status'='running' ORDER BY seq LIMIT 1",
		contract.StackLogFamily, app, stack, logID, stackUnifiedExecutor).Scan(&key, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	row, err := contract.DecodeDocument(raw)
	if err != nil {
		return err
	}
	st, err := s.StackCommandExec.State(ctx, tx, key, app)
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
	if err := contract.SaveDocument(ctx, tx, contract.StackLogFamily, key, row); err != nil {
		return err
	}
	return tx.Commit()
}
