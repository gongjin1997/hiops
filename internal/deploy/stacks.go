package deploy

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/store"
)

const StackPrefix = ServicePrefix + "/stack"

const (
	stackGroupFamily = "dp_stack_group_t"
	stackDataFamily  = "dp_stack_data_t"
	stackLogFamily   = "dp_stack_log_t"
)

var stackGroupName = regexp.MustCompile(`^[\p{Han}a-zA-Z0-9_.-]{1,100}$`)

func (s service) registerStacks(m *http.ServeMux, access func(http.Handler) http.Handler) {
	for name, op := range map[string]operation{
		"addGroup": s.saveStackGroup, "queryGroup": s.queryStackGroups, "delGroup": s.deleteStackGroup,
		"addStack": s.saveStack, "queryStack": s.queryStacks, "delStack": s.deleteStack, "queryStackLog": s.queryStackLog, "deployStack": s.deployStack,
	} {
		m.Handle("POST "+StackPrefix+"/"+name, access(s.handle(op)))
	}
}

func (s service) saveStackGroup(r *http.Request, in document) (reply, error) {
	app, actor, id := appID(r), r.Header.Get("userid"), in.string("groupId")
	name, templateID := in.string("groupName"), in.string("appModelId")
	if templateID == "" {
		return reply{}, modelError("堆栈组名称或应用模板无效")
	}
	raw, ok := in["appStackId"].([]any)
	if !ok {
		return reply{}, modelError("堆栈列表不能为空")
	}
	members, err := documentIDs(raw)
	if err != nil {
		return reply{}, err
	}
	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	now := time.Now().Format(timeFormat)
	var group document
	if id == "" {
		id = uuid()
		group = document{"groupId": id, "appId": app, "createBy": actor, "createTime": now}
	} else {
		group, err = findDocument(ctx, tx, stackGroupFamily, id, "groupId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("编辑堆栈组不存在")
		}
		if err != nil {
			return reply{}, err
		}
	}
	sourceJob, err := stackGroupSourceJob(ctx, tx, app, group)
	if err != nil {
		return reply{}, err
	}
	if !stackGroupName.MatchString(name) && !(sourceJob != "" && group.string("groupName") == name && validStackHostMetadata(name)) {
		return reply{}, modelError("堆栈组名称或应用模板无效")
	}
	if sourceJob != "" {
		if group.string("appModelId") != templateID {
			return reply{}, modelError("堆栈组不能更改原作业的应用模板")
		}
	} else if _, err = findDocument(ctx, tx, modelFamily, templateID, "amId", app, true); errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("应用模板不存在或不可访问")
	} else if err != nil {
		return reply{}, err
	}
	for _, member := range members {
		if sourceJob != "" && sourceJob == member {
			continue
		}
		stack, err := findDocument(ctx, tx, stackDataFamily, member, "stackId", app, false)
		if errors.Is(err, sql.ErrNoRows) || err == nil && stack.string("groupId") != id {
			return reply{}, modelError("堆栈成员不属于该组")
		}
		if err != nil {
			return reply{}, err
		}
	}
	if sourceJob != "" {
		members = []string{sourceJob}
		group["modelJobId"] = sourceJob
	}
	if err := checkStackGroupName(ctx, tx, app, id, group.string("groupName"), name); err != nil {
		return reply{}, err
	}
	group["groupName"], group["appModelId"], group["appStackId"] = name, templateID, members
	group["lastUpdateBy"], group["lastUpdateTime"] = actor, now
	if err = saveDocument(ctx, tx, stackGroupFamily, id, group); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "stack.group.save", id)
	return reply{Code: "200", Data: group}, nil
}

func (s service) saveStack(r *http.Request, in document) (reply, error) {
	app, actor := appID(r), r.Header.Get("userid")
	id := in.string("id")
	if id == "" {
		id = in.string("stackId")
	}
	manualValidation := validateStackRecord(in, false)
	if manualValidation != nil && id == "" {
		return reply{}, manualValidation
	}
	group := in.string("groupId")
	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	now := time.Now().Format(timeFormat)
	var stack document
	var beforeGroup string
	if id == "" {
		id = uuid()
		stack = document{"stackId": id, "appId": app, "createBy": actor, "createTime": now, "runningStatus": "create"}
	} else {
		stack, err = findDocument(ctx, tx, stackDataFamily, id, "stackId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			if manualValidation != nil {
				return reply{}, manualValidation
			}
			return reply{}, modelError("堆栈不存在")
		}
		if err != nil {
			return reply{}, err
		}
		beforeGroup = stack.string("groupId")
	}
	modelOrigin := stack.string("modelJobId") != "" && stack.string("modelTaskId") != ""
	if modelOrigin {
		if err := validateStackRecord(in, true); err != nil {
			return reply{}, err
		}
		if !validStackHostMetadata(in.string("hostName")) || !validStackHostMetadata(in.string("hostIp")) {
			return reply{}, modelError("堆栈主机名称或地址无效")
		}
	} else if manualValidation != nil {
		return reply{}, manualValidation
	}
	target, err := findDocument(ctx, tx, stackGroupFamily, group, "groupId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("groupId取值时无效的")
	}
	if err != nil {
		return reply{}, err
	}
	if err := checkStackEndpoint(ctx, tx, app, id, in.string("hostIp"), in.string("port")); err != nil {
		return reply{}, err
	}
	if beforeGroup != group {
		targetSource, err := stackGroupSourceJob(ctx, tx, app, target)
		if err != nil {
			return reply{}, err
		}
		if beforeGroup != "" {
			if _, err = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=jsonb_set(payload,'{appStackId}',(payload->'appStackId')-$3::text)
WHERE family=$1 AND id=$2 AND payload->>'appId'=$4 AND jsonb_typeof(payload->'appStackId')='array'
  AND coalesce(payload->>'modelJobId','')<>$3`, stackGroupFamily, beforeGroup, id, app); err != nil {
				return reply{}, err
			}
		}
		if targetSource == "" {
			members, _ := target["appStackId"].([]any)
			for _, member := range members {
				if member == id {
					return reply{}, modelError("堆栈记录与分组成员登记冲突")
				}
			}
			target["appStackId"] = append(members, id)
			if err = saveDocument(ctx, tx, stackGroupFamily, group, target); err != nil {
				return reply{}, err
			}
		}
	}
	if modelOrigin {
		commands, err := modelStackCommands(in["command"])
		if err != nil {
			return reply{}, err
		}
		in["command"] = commands
		invalidateChangedStackStatus(stack, in)
	}
	setStackRecordFields(stack, in, actor, now)
	if pending := stack.string("stackConfigPendingId"); pending != "" {
		w, err := s.readStackConfigWork(ctx, tx, s.parameterEnvironment, app, pending)
		if err != nil {
			return reply{}, err
		}
		if w.State == "running" && !stackConfigMemberMatches(stack, w.Order) {
			if err = s.closeStackConfig(ctx, tx, w, "fail", "堆栈成员、工作目录或配置命令已变更"); err != nil {
				return reply{}, err
			}
			delete(stack, "stackConfigPendingId")
		}
	}
	if err = saveDocument(ctx, tx, stackDataFamily, id, stack); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "stack.save", id)
	return reply{Code: "200", Data: id}, nil
}

func checkStackGroupName(ctx context.Context, tx *sql.Tx, app, id, before, name string) error {
	if before == name {
		return nil
	}
	var duplicate bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1
 AND payload->>'appId'=$2 AND id<>$3 AND payload->>'groupName'=$4)`, stackGroupFamily, app, id, name).Scan(&duplicate)
	if err != nil {
		return err
	}
	if duplicate {
		return modelError("堆栈组名称冲突！")
	}
	return nil
}

func validateStackRecord(in document, model bool) error {
	group, address, port := in.string("groupId"), in.string("hostIp"), in.string("port")
	host := in.string("hostName")
	number, err := strconv.Atoi(port)
	_, addressErr := netip.ParseAddr(address)
	if (addressErr != nil && !model) ||
		err != nil || number < 1 || number > 65535 || group == "" || strings.TrimSpace(host) == "" {
		return modelError("堆栈主机、端口或 groupId 无效")
	}
	commands, ok := cloudELBObjects(in["command"])
	if !ok {
		return modelError("堆栈命令须为对象数组")
	}
	for _, cmd := range commands {
		if cmd.string("type") == "config" {
			if _, _, err := stackConfigSelection(cmd.string("script"), in.string("workPath")); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkStackEndpoint(ctx context.Context, tx *sql.Tx, app, id, address, port string) error {
	var duplicate bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1
 AND payload->>'appId'=$2 AND id<>$3 AND payload->>'hostIp'=$4 AND payload->>'port'=$5)`, stackDataFamily, app, id, address, port).Scan(&duplicate)
	if err != nil {
		return err
	}
	if duplicate {
		return modelError("hostIp+port+appid已经存在对应运维数据")
	}
	return nil
}

func setStackRecordFields(stack, in document, actor, now string) {
	for _, key := range []string{"hostIp", "port", "groupId", "hostName", "processRule", "workPath", "runUser", "logPath"} {
		stack[key] = in.string(key)
	}
	delete(stack, "pluginType")
	stack["command"], stack["lastUpdateBy"], stack["lastUpdateTime"] = in["command"], actor, now
}

func (s service) queryStackGroups(r *http.Request, in document) (reply, error) {
	return s.listStacks(r, in, stackGroupFamily, "groupId", []string{"groupId", "appModelId"}, []string{"groupName"})
}

func (s service) queryStacks(r *http.Request, in document) (reply, error) {
	if in.string("groupId") == "" {
		return reply{}, modelError("groupId不能为空")
	}
	return s.listStacks(r, in, stackDataFamily, "stackId", []string{"groupId", "stackId", "port"}, []string{"hostName", "hostIp"})
}

func (s service) queryStackLog(r *http.Request, in document) (reply, error) {
	if in.string("stackId") == "" {
		return reply{}, modelError("stackId不能为空")
	}
	if selected := in.string("stackLogId"); selected != "" {
		in["logId"] = selected
	}
	if err := s.refreshStackConfig(r.Context(), appID(r), in.string("stackId"), in.string("logId")); err != nil {
		return reply{}, err
	}
	if err := s.refreshStackStatus(r.Context(), appID(r), in.string("stackId"), in.string("logId")); err != nil {
		return reply{}, err
	}
	if err := s.refreshStackScript(r.Context(), appID(r), in.string("stackId"), in.string("logId")); err != nil {
		return reply{}, err
	}
	return s.listStacks(r, in, stackLogFamily, "logId", []string{"stackId", "logId"}, nil)
}

func (s service) listStacks(r *http.Request, in document, family, idKey string, exact, partial []string) (reply, error) {
	page, size, err := pagination(in)
	if err != nil {
		return reply{}, err
	}
	args := []any{family, appID(r)}
	query := `SELECT id,payload FROM ` + store.LegacyTablePrefix + `deployment_doc WHERE family=$1 AND payload->>'appId'=$2`
	for _, field := range exact {
		value := in.string(field)
		if value == "" {
			continue
		}
		args = append(args, value)
		sqlField := "payload->>'" + field + "'"
		if field == idKey {
			sqlField = "id"
		}
		query += " AND " + sqlField + "=$" + strconv.Itoa(len(args))
	}
	for _, field := range partial {
		if value := in.string(field); value != "" {
			args = append(args, value)
			query += " AND strpos(payload->>'" + field + "',$" + strconv.Itoa(len(args)) + ")>0"
		}
	}
	query += " ORDER BY payload->>'lastUpdateTime' DESC NULLS LAST,seq DESC"
	if page > 0 {
		query += " LIMIT $" + strconv.Itoa(len(args)+1) + " OFFSET $" + strconv.Itoa(len(args)+2)
		args = append(args, size, (page-1)*size)
	}
	rows, err := s.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		return reply{}, err
	}
	docs, err := readDocuments(rows, idKey)
	if family == stackDataFamily {
		for _, row := range docs {
			delete(row, "stackConfigPendingId")
			delete(row, "stackStatusPendingId")
			delete(row, "stackStatusPrevious")
		}
	}
	return reply{Code: "200", Data: docs}, err
}

func (s service) deleteStackGroup(r *http.Request, in document) (reply, error) {
	return s.deleteStacks(r, in, stackGroupFamily)
}

func (s service) deleteStack(r *http.Request, in document) (reply, error) {
	return s.deleteStacks(r, in, stackDataFamily)
}

func (s service) deleteStacks(r *http.Request, in document, family string) (reply, error) {
	raw, _ := in["ids"].([]any)
	if len(raw) == 0 {
		return reply{}, modelError("ids列表不能为空！")
	}
	ids, err := documentIDs(raw)
	if err != nil {
		return reply{}, err
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	manualGroups := make([]string, 0, len(ids))
	for _, id := range ids {
		row, err := findDocument(ctx, tx, family, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("堆栈或堆栈组不存在")
		} else if err != nil {
			return reply{}, err
		}
		if family == stackDataFamily && row.string("stackConfigPendingId") != "" {
			w, e := s.readStackConfigWork(ctx, tx, s.parameterEnvironment, app, row.string("stackConfigPendingId"))
			if e != nil {
				return reply{}, e
			}
			if e = s.closeStackConfig(ctx, tx, w, "fail", "堆栈成员已删除"); e != nil {
				return reply{}, e
			}
		}
		if family == stackGroupFamily {
			row["groupId"] = id
			source, err := stackGroupSourceJob(ctx, tx, app, row)
			if err != nil {
				return reply{}, err
			}
			if source == "" {
				manualGroups = append(manualGroups, id)
			}
		}
	}
	if family == stackGroupFamily {
		var hasMembers bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'groupId'=ANY($3))`, stackDataFamily, app, pq.Array(manualGroups)).Scan(&hasMembers); err != nil {
			return reply{}, err
		}
		if hasMembers {
			return reply{}, modelError("请先删除分组内的堆栈")
		}
	} else {
		if _, err = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc
SET payload=jsonb_set(payload,'{appStackId}',(payload->'appStackId')-$3::text[])
WHERE family=$1 AND payload->>'appId'=$2 AND jsonb_typeof(payload->'appStackId')='array' AND (payload->'appStackId') ?| $3 AND coalesce(payload->>'modelJobId','')<>ALL($3)`, stackGroupFamily, app, pq.Array(ids)); err != nil {
			return reply{}, err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'appId'=$2 AND id=ANY($3)`, family, app, pq.Array(ids)); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "stack.delete", strings.Join(ids, ","))
	return reply{Code: "200"}, nil
}
