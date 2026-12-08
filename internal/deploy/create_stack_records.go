package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/store"
	"strings"
	"time"
	"unicode/utf16"
)

type modelStackOrigin struct {
	App, Actor, Job, Task, Model string
}

type modelStackHost struct {
	LogID, Name, Address string
}

const catalogStatusName = "状态检查"
const catalogStatusBuiltin = "stack-status-v1"

func (o modelStackOrigin) groupID() string {
	return resourceNetworkID("model-stack-group-v1", o.App, o.Job, o.Task)[:32]
}

func (o modelStackOrigin) check(ctx context.Context, tx *sql.Tx) error {
	if o.App == "" || o.Actor == "" || o.Job == "" || o.Task == "" || o.Model == "" {
		return modelError("运维堆栈缺少原作业身份")
	}
	job, err := findDocument(ctx, tx, modelJobFamily, o.Job, "jobId", o.App, false)
	if errors.Is(err, sql.ErrNoRows) {
		return modelError("运维堆栈原作业不存在或不可访问")
	}
	if err != nil {
		return err
	}
	if job.string("createBy") != o.Actor || job.string("amId") != o.Model || !modelTaskMember(job, o.Task, catalogStepType) {
		return modelError("运维堆栈与原任务身份不匹配")
	}
	return nil
}

func saveModelStackGroup(ctx context.Context, tx *sql.Tx, o modelStackOrigin, name string, now time.Time) (document, error) {
	if !validStackHostMetadata(name) {
		return nil, modelError("堆栈组名称或应用模板无效")
	}
	// Manual edits use the same environment-scoped transaction lock.
	if err := lockModelWrites(ctx, tx); err != nil {
		return nil, err
	}
	if err := o.check(ctx, tx); err != nil {
		return nil, err
	}
	id := o.groupID()
	existing, found, err := readModelStackRecord(ctx, tx, stackGroupFamily, id, "groupId", o.App)
	if err != nil {
		return nil, err
	}
	if found {
		if !o.owns(existing) {
			return nil, modelError("运维堆栈组已被其他记录占用")
		}
		return existing, nil
	}
	if err := checkStackGroupName(ctx, tx, o.App, id, "", name); err != nil {
		return nil, err
	}
	stamp := now.Format(timeFormat)
	group := document{"groupId": id, "groupName": name, "appId": o.App, "appModelId": o.Model,
		"appStackId": []string{o.Job}, "createBy": o.Actor, "createTime": stamp, "lastUpdateBy": o.Actor,
		"lastUpdateTime": stamp, "modelJobId": o.Job, "modelTaskId": o.Task}
	return group, insertModelStackRecord(ctx, tx, stackGroupFamily, id, group)
}

func saveModelStackHost(ctx context.Context, tx *sql.Tx, o modelStackOrigin, groupID string, spec document, host modelStackHost, now time.Time) (string, error) {
	if groupID == "" || groupID != o.groupID() || !validStackHostMetadata(host.LogID) {
		return "", modelError("运维堆栈主机缺少原日志记录")
	}
	if err := lockModelWrites(ctx, tx); err != nil {
		return "", err
	}
	group, found, err := readModelStackRecord(ctx, tx, stackGroupFamily, groupID, "groupId", o.App)
	if err != nil {
		return "", err
	}
	if !found || !o.owns(group) {
		return "", modelError("运维堆栈组不属于原作业")
	}
	id := resourceNetworkID("model-stack-host-v1", groupID, host.LogID)[:32]
	existing, found, err := readModelStackRecord(ctx, tx, stackDataFamily, id, "stackId", o.App)
	if err != nil {
		return "", err
	}
	if found {
		if !o.owns(existing) || existing.string("modelHostLogId") != host.LogID ||
			existing.string("modelGroupId") != groupID {
			return "", modelError("运维堆栈主机已被其他记录占用")
		}
		return id, nil
	}
	in := document{"groupId": groupID, "hostName": host.Name, "hostIp": host.Address}
	for _, k := range []string{"port", "processRule", "workPath", "runUser", "logPath", "command"} {
		in[k] = spec[k]
	}
	if err := validateStackRecord(in, true); err != nil {
		return "", err
	}
	if !validStackHostMetadata(host.Name) || !validStackHostMetadata(host.Address) {
		return "", modelError("堆栈主机名称或地址无效")
	}
	for _, key := range []string{"processRule", "workPath", "runUser", "logPath"} {
		if strings.TrimSpace(in.string(key)) == "" {
			return "", modelError("堆栈缺少 " + key)
		}
	}
	commands, err := modelStackCommands(in["command"])
	if err != nil {
		return "", err
	}
	in["command"] = commands
	if err := checkStackEndpoint(ctx, tx, o.App, id, host.Address, in.string("port")); err != nil {
		return "", err
	}
	stamp := now.Format(timeFormat)
	stack := document{"stackId": id, "appId": o.App, "appModelId": o.Model, "createBy": o.Actor, "createTime": stamp,
		"runningStatus": "create", "modelJobId": o.Job, "modelTaskId": o.Task, "modelGroupId": groupID, "modelHostLogId": host.LogID}
	setStackRecordFields(stack, in, o.Actor, stamp)
	if err := insertModelStackRecord(ctx, tx, stackDataFamily, id, stack); err != nil {
		return "", err
	}
	return id, nil
}

func (o modelStackOrigin) owns(d document) bool {
	return o.App != "" && o.Actor != "" && o.Job != "" && o.Task != "" && o.Model != "" &&
		d.string("appId") == o.App && d.string("createBy") == o.Actor && d.string("appModelId") == o.Model &&
		d.string("modelJobId") == o.Job && d.string("modelTaskId") == o.Task
}

func validStackHostMetadata(value string) bool {
	return value != "" && !strings.ContainsRune(value, 0)
}

func modelStackCommands(raw any) ([]document, error) {
	commands, ok := cloudELBObjects(raw)
	if !ok {
		return nil, modelError("堆栈命令须为对象数组")
	}
	out := make([]document, 0, len(commands)+1)
	seen := make(map[string]bool, len(commands))
	for _, cmd := range commands {
		name, ok := cmd["name"].(string)
		if !ok || strings.TrimSpace(name) == "" || len(utf16.Encode([]rune(name))) > 15 || seen[name] {
			return nil, modelError("堆栈命令名称无效或重复")
		}
		kind := cmd.string("type")
		if kind == "" {
			kind = "script"
		}
		value, present := cmd["script"]
		text, isText := value.(string)
		if value != nil && !isText || kind != "script" && kind != "config" {
			return nil, modelError("堆栈命令类型或内容无效")
		}
		if kind == "config" {
			if _, _, err := stackConfigSelection(text, "/"); err != nil {
				return nil, err
			}
		}
		seen[name] = true
		if strings.Contains(name, catalogStatusName) {
			continue
		}
		entry := document{"name": name, "type": kind}
		if present {
			entry["script"] = value
		}
		out = append(out, entry)
	}
	// The original catalog always appends one system status operation. A
	// server-owned marker selects the registered read-only Go implementation.
	return append(out, document{"name": catalogStatusName, "type": "script", "script": "", "builtin": catalogStatusBuiltin}), nil
}

func readModelStackRecord(ctx context.Context, tx *sql.Tx, family, id, key, app string) (document, bool, error) {
	row, err := findDocument(ctx, tx, family, id, key, app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return row, err == nil, err
}

func insertModelStackRecord(ctx context.Context, tx *sql.Tx, family, id string, row document) error {
	payload, err := json.Marshal(row)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES($1,$2,$3)
 ON CONFLICT(family,id) DO NOTHING`, family, id, payload)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return modelError("运维堆栈标识已被占用")
	}
	return err
}

// Imported model groups identify their job in appStackId. Recognize that
// historical shape only when the referenced job belongs to the same app and
// template. Manual group membership is otherwise interpreted as before.
func stackGroupSourceJob(ctx context.Context, tx *sql.Tx, app string, group document) (string, error) {
	if source := group.string("modelJobId"); source != "" {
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
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc
 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'amId'=$4)
 AND NOT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$5 AND id=$2 AND payload->>'appId'=$3
 AND payload->>'groupId'=$6)`,
		modelJobFamily, source, app, group.string("appModelId"), stackDataFamily, group.string("groupId")).Scan(&sameOrigin)
	if !sameOrigin {
		return "", err
	}
	return source, err
}
