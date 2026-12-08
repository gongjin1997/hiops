package deploy

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const stackSaltExecutor = "salt-stack-script"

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
	command, err := selectStackCommand(stack, commandName)
	if err != nil {
		return reply{}, err
	}
	if stackStatusCommand(stack, command) {
		switch in.string("pluginType") {
		case "", "saltstack", "go":
			return s.deployStackStatus(r, app, actor, stackID)
		default:
			return reply{}, modelError("内置堆栈检查类型无效")
		}
	}
	if command.string("builtin") == catalogStatusBuiltin {
		return reply{}, modelError("内置检查没有原模型目录绑定")
	}
	if command.string("type") == "config" {
		switch in.string("pluginType") {
		case "", "go", "saltstack":
			native := s.hasStackConfigRule(app, command)
			if native || in.string("pluginType") == "go" || s.provider == nil || s.provider.cloudRuntime == nil || !s.provider.cloudRuntime.saltDirectoryReady() {
				return s.deployStackConfig(r, app, actor, stackID, commandName)
			}
		}
	}
	if plugin := in.string("pluginType"); plugin != "" && plugin != "saltstack" {
		return reply{}, modelError("当前堆栈执行器仅登记 SaltStack")
	}
	if s.checkManagedTargets == nil || s.provider == nil || s.provider.cloudRuntime == nil || !s.provider.cloudRuntime.saltDirectoryReady() {
		return reply{}, modelError("未配置堆栈操作的原 Salt 提供方")
	}
	cloud := s.provider.cloudRuntime
	host, user := stack.string("hostName"), stack.string("runUser")
	if !validCloudComputeID(host) || !saltVariable.MatchString(user) || len(user) > 32 {
		return reply{}, modelError("堆栈主机或执行用户无效")
	}
	approved, err := cloud.registeredSaltCommand(r, user, command.string("script"))
	if err != nil {
		return reply{}, err
	}
	mode := command.string("type")
	var config document
	if mode == "config" {
		if approved.StackConfig == nil || !filepath.IsAbs(cloud.catalog.SaltFileRoot) {
			return reply{}, modelError("未登记该堆栈配置及文件共享目录")
		}
		config, err = s.prepareStackConfig(ctx, app, stack.string("workPath"), approved.Content, *approved.StackConfig)
		if err != nil {
			return reply{}, err
		}
	}
	allowed, err := s.checkManagedTargets(r, []string{host})
	if err != nil {
		return reply{}, err
	}
	if !allowed {
		return reply{}, modelError("当前环境未授权执行此节点")
	}
	ping, err := cloud.saltMasterOperation(ctx, "saltstack", document{"client": "local", "fun": "test.ping", "type": "saltstack", "tgt": []string{host}})
	if err != nil {
		return reply{}, err
	}
	hostState := ping.objects("return")
	if len(hostState) != 1 || hostState[0][host] != true {
		return reply{}, modelError("堆栈节点不可接通")
	}
	allowed, err = s.checkManagedTargets(r, []string{host})
	if err != nil {
		return reply{}, err
	}
	if !allowed {
		return reply{}, modelError("节点或环境授权已变更")
	}

	id := uuid()
	directory, file := cloud.catalog.SaltScriptRoot, "stack-"+id+".sh"
	if mode == "config" {
		directory, file = cloud.catalog.SaltFileRoot, "stack-"+id+"-"+config.string("name")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return reply{}, modelError("Salt 主控脚本目录不可用")
	}
	defer root.Close()
	content := approved.Content
	if mode == "config" {
		content = config.string("content")
	}
	if err := writeSaltScript(root, file, content); err != nil {
		return reply{}, err
	}
	row, err := s.reserveStackScript(ctx, app, actor, id, file, stack, command, config)
	if err != nil {
		_ = root.Remove(file)
		return reply{}, err
	}
	var jid string
	var callErr error
	if mode == "config" {
		jid, callErr = cloud.submitSaltPackage(ctx, host, file, config.string("target"))
	} else {
		jid, callErr = cloud.submitSaltScript(ctx, host, file, user, "saltstack")
	}
	row["jid"], row["status"] = jid, "running"
	if callErr != nil {
		row["status"] = "unconfirmed"
		addStackScriptLog(row, "failLog", "未收到完整回执，请核对节点执行状态")
	} else {
		addStackScriptLog(row, "scriptLogEnd", "原 Salt 主控已确认操作")
	}
	if err := s.persistStackScript(ctx, app, "dispatching", row); err != nil {
		return reply{}, err
	}
	s.record(r, "stack.deploy", id)
	return reply{Code: "200", Fields: document{"jobId": id}}, nil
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

func (s service) reserveStackScript(ctx context.Context, app, actor, id, file string, stack, command, config document) (document, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	stackID := stack.string("stackId")
	current, err := findDocument(ctx, tx, stackDataFamily, stackID, "stackId", app, false)
	if err != nil {
		return nil, err
	}
	currentCommand, err := selectStackCommand(current, command.string("name"))
	if err != nil {
		return nil, err
	}
	if current.string("hostName") != stack.string("hostName") || current.string("runUser") != stack.string("runUser") ||
		currentCommand.string("script") != command.string("script") || currentCommand.string("type") != command.string("type") ||
		current.string("workPath") != stack.string("workPath") {
		return nil, modelError("运维堆栈在批准过程中已更新，请重新操作")
	}
	active, err := stackOperationPending(ctx, tx, app, stackID)
	if err != nil {
		return nil, err
	}
	if active {
		return nil, modelError("当前堆栈仍有待确认或运行的操作")
	}
	now := time.Now().Format(timeFormat)
	row := document{"logId": id, "stackId": stackID, "appId": app, "createBy": actor, "createDate": now,
		"hostName": stack["hostName"], "hostIp": stack["hostIp"], "port": stack["port"], "execUser": stack["runUser"],
		"exeType": command["name"], "pluginType": "saltstack", "executor": stackSaltExecutor, "status": "dispatching",
		"filePath": file, "timeOut": "1500", "execResult": []document{}}
	row["operationType"] = command["type"]
	if config != nil {
		row["configurationId"], row["configurationTarget"], row["configurationVersion"] = config["id"], config["target"], config["version"]
	}
	if err := saveDocument(ctx, tx, stackLogFamily, id, row); err != nil {
		return nil, err
	}
	return row, tx.Commit()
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

func (s service) persistStackScript(ctx context.Context, app, old string, row document) error {
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	tx, err := s.lockWrites(persist)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := findDocument(persist, tx, stackLogFamily, row.string("logId"), "logId", app, false)
	if err != nil {
		return err
	}
	if current.string("status") != old {
		return nil
	}
	if err := saveDocument(persist, tx, stackLogFamily, row.string("logId"), row); err != nil {
		return err
	}
	return tx.Commit()
}

func (s service) refreshStackScript(ctx context.Context, app, stack, logID string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil || !s.provider.cloudRuntime.saltDirectoryReady() {
		return nil
	}
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT payload FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND payload->>'appId'=$2"+
		" AND payload->>'stackId'=$3 AND ($4='' OR id=$4) AND payload->>'executor'=$5 AND payload->>'status'='running' ORDER BY seq LIMIT 1",
		stackLogFamily, app, stack, logID, stackSaltExecutor).Scan(&raw)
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
	cloud := s.provider.cloudRuntime
	check, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	value, err := cloud.lookupSaltHost(check, row.string("hostName"), row.string("jid"), "saltstack")
	resultFields, _ := value.(map[string]any)
	result := document(resultFields)
	config := row.string("operationType") == "config"
	if err != nil || value == nil || !config && result.string("retcode") == "" {
		created, parseErr := time.ParseInLocation(timeFormat, row.string("createDate"), time.Local)
		if parseErr == nil && time.Since(created) > 1500*time.Second {
			row["status"] = "timeout"
			addStackScriptLog(row, "TimeOut", "没有收到堆栈操作的终态")
			return s.persistStackScript(ctx, app, "running", row)
		}
		return nil
	}
	row["status"] = "success"
	if config {
		if saltConfirmedPackageResult(value, row.string("configurationTarget"), row.string("filePath")) {
			addStackScriptLog(row, "checkJid", "已确认分发到登记路径")
		} else {
			row["status"] = "fail"
			addStackScriptLog(row, "checkJid", "分发回执未确认登记路径")
		}
	} else {
		if result.string("retcode") != "0" {
			row["status"] = "fail"
		}
		addStackScriptLog(row, "checkJid", strings.TrimSpace(result.string("stderr")+"\n"+result.string("stdout")))
	}
	if err := s.persistStackScript(ctx, app, "running", row); err != nil {
		return err
	}
	file, prefix := row.string("filePath"), "stack-"+row.string("logId")
	directory, clean := cloud.catalog.SaltScriptRoot, file == prefix+".sh"
	if config {
		directory, clean = cloud.catalog.SaltFileRoot, validCloudComputeID(file) && strings.HasPrefix(file, prefix+"-")
	}
	if clean {
		if root, err := os.OpenRoot(directory); err == nil {
			_ = root.Remove(file)
			_ = root.Close()
		}
	}
	return nil
}
