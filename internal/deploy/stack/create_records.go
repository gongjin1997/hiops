package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf16"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

type ModelStackOrigin struct {
	App, Actor, Job, Task, Model string
}

type ModelStackHost struct {
	LogID, Name, Address string
}

const CatalogStatusName = "状态检查"
const CatalogStatusBuiltin = "stack-status-v1"

func (o ModelStackOrigin) groupID() string {
	return contract.ResourceNetworkID("model-stack-group-v1", o.App, o.Job, o.Task)[:32]
}

func (o ModelStackOrigin) check(ctx context.Context, tx *sql.Tx) error {
	if o.App == "" || o.Actor == "" || o.Job == "" || o.Task == "" || o.Model == "" {
		return contract.ModelError("运维堆栈缺少原作业身份")
	}
	job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, o.Job, "jobId", o.App, false)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.ModelError("运维堆栈原作业不存在或不可访问")
	}
	if err != nil {
		return err
	}
	if job.String("createBy") != o.Actor || job.String("amId") != o.Model || !runconfig.ModelTaskMember(job, o.Task, contract.CatalogStepType) {
		return contract.ModelError("运维堆栈与原任务身份不匹配")
	}
	return nil
}

func SaveModelStackGroup(ctx context.Context, tx *sql.Tx, o ModelStackOrigin, name string, now time.Time) (contract.Document, error) {
	if !validStackHostMetadata(name) {
		return nil, contract.ModelError("堆栈组名称或应用模板无效")
	}
	// Manual edits use the same environment-scoped transaction lock.
	if err := contract.LockModelWrites(ctx, tx); err != nil {
		return nil, err
	}
	if err := o.check(ctx, tx); err != nil {
		return nil, err
	}
	id := o.groupID()
	existing, found, err := readModelStackRecord(ctx, tx, contract.StackGroupFamily, id, "groupId", o.App)
	if err != nil {
		return nil, err
	}
	if found {
		if !o.owns(existing) {
			return nil, contract.ModelError("运维堆栈组已被其他记录占用")
		}
		return existing, nil
	}
	if err := checkStackGroupName(ctx, tx, o.App, id, "", name); err != nil {
		return nil, err
	}
	stamp := now.Format(contract.TimeFormat)
	group := contract.Document{"groupId": id, "groupName": name, "appId": o.App, "appModelId": o.Model,
		"appStackId": []string{o.Job}, "createBy": o.Actor, "createTime": stamp, "lastUpdateBy": o.Actor,
		"lastUpdateTime": stamp, "modelJobId": o.Job, "modelTaskId": o.Task}
	return group, insertModelStackRecord(ctx, tx, contract.StackGroupFamily, id, group)
}

func SaveModelStackHost(ctx context.Context, tx *sql.Tx, o ModelStackOrigin, groupID string, spec contract.Document, host ModelStackHost, now time.Time) (string, error) {
	if groupID == "" || groupID != o.groupID() || !validStackHostMetadata(host.LogID) {
		return "", contract.ModelError("运维堆栈主机缺少原日志记录")
	}
	if err := contract.LockModelWrites(ctx, tx); err != nil {
		return "", err
	}
	group, found, err := readModelStackRecord(ctx, tx, contract.StackGroupFamily, groupID, "groupId", o.App)
	if err != nil {
		return "", err
	}
	if !found || !o.owns(group) {
		return "", contract.ModelError("运维堆栈组不属于原作业")
	}
	id := contract.ResourceNetworkID("model-stack-host-v1", groupID, host.LogID)[:32]
	existing, found, err := readModelStackRecord(ctx, tx, contract.StackDataFamily, id, "stackId", o.App)
	if err != nil {
		return "", err
	}
	if found {
		if !o.owns(existing) || existing.String("modelHostLogId") != host.LogID ||
			existing.String("modelGroupId") != groupID {
			return "", contract.ModelError("运维堆栈主机已被其他记录占用")
		}
		return id, nil
	}
	in := contract.Document{"groupId": groupID, "hostName": host.Name, "hostIp": host.Address}
	for _, k := range []string{"port", "processRule", "workPath", "runUser", "logPath", "command"} {
		in[k] = spec[k]
	}
	if err := validateStackRecord(in, true); err != nil {
		return "", err
	}
	if !validStackHostMetadata(host.Name) || !validStackHostMetadata(host.Address) {
		return "", contract.ModelError("堆栈主机名称或地址无效")
	}
	for _, key := range []string{"processRule", "workPath", "runUser", "logPath"} {
		if strings.TrimSpace(in.String(key)) == "" {
			return "", contract.ModelError("堆栈缺少 " + key)
		}
	}
	commands, err := ModelStackCommands(in["command"])
	if err != nil {
		return "", err
	}
	in["command"] = commands
	if err := checkStackEndpoint(ctx, tx, o.App, id, host.Address, in.String("port")); err != nil {
		return "", err
	}
	stamp := now.Format(contract.TimeFormat)
	stack := contract.Document{"stackId": id, "appId": o.App, "appModelId": o.Model, "createBy": o.Actor, "createTime": stamp,
		"runningStatus": "create", "modelJobId": o.Job, "modelTaskId": o.Task, "modelGroupId": groupID, "modelHostLogId": host.LogID}
	setStackRecordFields(stack, in, o.Actor, stamp)
	if err := insertModelStackRecord(ctx, tx, contract.StackDataFamily, id, stack); err != nil {
		return "", err
	}
	return id, nil
}

func (o ModelStackOrigin) owns(d contract.Document) bool {
	return o.App != "" && o.Actor != "" && o.Job != "" && o.Task != "" && o.Model != "" &&
		d.String("appId") == o.App && d.String("createBy") == o.Actor && d.String("appModelId") == o.Model &&
		d.String("modelJobId") == o.Job && d.String("modelTaskId") == o.Task
}

func validStackHostMetadata(value string) bool {
	return value != "" && !strings.ContainsRune(value, 0)
}

func ModelStackCommands(raw any) ([]contract.Document, error) {
	commands, ok := runconfig.CloudELBObjects(raw)
	if !ok {
		return nil, contract.ModelError("堆栈命令须为对象数组")
	}
	out := make([]contract.Document, 0, len(commands)+1)
	seen := make(map[string]bool, len(commands))
	for _, cmd := range commands {
		name, ok := cmd["name"].(string)
		if !ok || strings.TrimSpace(name) == "" || len(utf16.Encode([]rune(name))) > 15 || seen[name] {
			return nil, contract.ModelError("堆栈命令名称无效或重复")
		}
		kind := cmd.String("type")
		if kind == "" {
			kind = "script"
		}
		value, present := cmd["script"]
		text, isText := value.(string)
		if value != nil && !isText || kind != "script" && kind != "config" {
			return nil, contract.ModelError("堆栈命令类型或内容无效")
		}
		if kind == "config" {
			if _, _, err := StackConfigSelection(text, "/"); err != nil {
				return nil, err
			}
		}
		seen[name] = true
		if strings.Contains(name, CatalogStatusName) {
			continue
		}
		entry := contract.Document{"name": name, "type": kind}
		if present {
			entry["script"] = value
		}
		out = append(out, entry)
	}
	// The original catalog always appends one system status operation. A
	// server-owned marker selects the registered read-only Go implementation.
	return append(out, contract.Document{"name": CatalogStatusName, "type": "script", "script": "", "builtin": CatalogStatusBuiltin}), nil
}

func readModelStackRecord(ctx context.Context, tx *sql.Tx, family, id, key, app string) (contract.Document, bool, error) {
	row, err := contract.FindDocument(ctx, tx, family, id, key, app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return row, err == nil, err
}

func insertModelStackRecord(ctx context.Context, tx *sql.Tx, family, id string, row contract.Document) error {
	payload, err := json.Marshal(row)
	if err != nil {
		return err
	}
	table, hasFamily := contract.TableForFamily(family)
	var result sql.Result
	if hasFamily {
		result, err = tx.ExecContext(ctx, `INSERT INTO `+table+`(family,id,payload) VALUES($1,$2,$3)
 ON CONFLICT(family,id) DO NOTHING`, family, id, payload)
	} else {
		result, err = tx.ExecContext(ctx, `INSERT INTO `+table+`(id,payload) VALUES($1,$2)
 ON CONFLICT(id) DO NOTHING`, id, payload)
	}
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return contract.ModelError("运维堆栈标识已被占用")
	}
	return err
}

// Imported model groups identify their job in appStackId. Recognize that
// historical shape only when the referenced job belongs to the same app and
// template. Manual group membership is otherwise interpreted as before.
func stackGroupSourceJob(ctx context.Context, tx *sql.Tx, app string, group contract.Document) (string, error) {
	if source := group.String("modelJobId"); source != "" {
		return source, nil
	}
	items, _ := group["appStackId"].([]any)
	if len(items) != 1 {
		return "", nil
	}
	source, ok := items[0].(string)
	if !ok || source == "" {
		return "", nil
	}
	var sameOrigin bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_stacks
 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'amId'=$4)
 AND NOT EXISTS(SELECT 1 FROM deploy_stack_entries WHERE id=$2 AND payload->>'appId'=$3
 AND payload->>'groupId'=$5)`,
		contract.ModelJobFamily, source, app, group.String("appModelId"), group.String("groupId")).Scan(&sameOrigin)
	if !sameOrigin {
		return "", err
	}
	return source, err
}
