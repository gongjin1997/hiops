package stack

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

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

type Service struct {
	contract.Service
}

func New(base contract.Service) Service {
	return Service{Service: base}
}

var stackGroupName = regexp.MustCompile(`^[\p{Han}a-zA-Z0-9_.-]{1,100}$`)

func (s Service) RegisterStacks(m *http.ServeMux, access func(http.Handler) http.Handler) {
	for name, op := range map[string]contract.Operation{
		"addGroup": s.saveStackGroup, "queryGroup": s.queryStackGroups, "delGroup": s.deleteStackGroup,
		"addStack": s.saveStack, "queryStack": s.queryStacks, "delStack": s.deleteStack, "queryStackLog": s.queryStackLog, "deployStack": s.deployStack,
	} {
		m.Handle("POST "+contract.StackPrefix+"/"+name, access(s.Handle(op)))
	}
}

func (s Service) saveStackGroup(r *http.Request, in contract.Document) (contract.Reply, error) {
	app, actor, id := contract.AppID(r), r.Header.Get("userid"), in.String("groupId")
	name, templateID := in.String("groupName"), in.String("appModelId")
	if templateID == "" {
		return contract.Reply{}, contract.ModelError("堆栈组名称或应用模板无效")
	}
	raw, ok := in["appStackId"].([]any)
	if !ok {
		return contract.Reply{}, contract.ModelError("堆栈列表不能为空")
	}
	members, err := contract.DocumentIDs(raw)
	if err != nil {
		return contract.Reply{}, err
	}
	ctx := r.Context()
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	now := time.Now().Format(contract.TimeFormat)
	var group contract.Document
	if id == "" {
		id = contract.UUID()
		group = contract.Document{"groupId": id, "appId": app, "createBy": actor, "createTime": now}
	} else {
		group, err = contract.FindDocument(ctx, tx, contract.StackGroupFamily, id, "groupId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return contract.Reply{}, contract.ModelError("编辑堆栈组不存在")
		}
		if err != nil {
			return contract.Reply{}, err
		}
	}
	sourceJob, err := stackGroupSourceJob(ctx, tx, app, group)
	if err != nil {
		return contract.Reply{}, err
	}
	if !stackGroupName.MatchString(name) && !(sourceJob != "" && group.String("groupName") == name && validStackHostMetadata(name)) {
		return contract.Reply{}, contract.ModelError("堆栈组名称或应用模板无效")
	}
	if sourceJob != "" {
		if group.String("appModelId") != templateID {
			return contract.Reply{}, contract.ModelError("堆栈组不能更改原作业的应用模板")
		}
	} else if _, err = contract.FindDocument(ctx, tx, contract.ModelFamily, templateID, "amId", app, true); errors.Is(err, sql.ErrNoRows) {
		return contract.Reply{}, contract.ModelError("应用模板不存在或不可访问")
	} else if err != nil {
		return contract.Reply{}, err
	}
	if version := in.String("amVersion"); version != "" && sourceJob == "" {
		if group.String("amVersion") != "" && group.String("amVersion") != version || group.String("appModelId") != "" && group.String("appModelId") != templateID {
			return contract.Reply{}, contract.ModelError("不能改变堆栈组的部署版本")
		}
		if err = pinLegacyVersion(ctx, tx, s.ParameterEnvironment, app, templateID, version); err != nil {
			return contract.Reply{}, err
		}
		group["amVersion"] = version
	}
	if group.String("amVersion") != "" && group.String("appModelId") != "" && group.String("appModelId") != templateID {
		return contract.Reply{}, contract.ModelError("不能改变堆栈组的应用模板")
	}
	for _, member := range members {
		if sourceJob != "" && sourceJob == member {
			continue
		}
		stack, err := contract.FindDocument(ctx, tx, contract.StackDataFamily, member, "stackId", app, false)
		if errors.Is(err, sql.ErrNoRows) || err == nil && stack.String("groupId") != id {
			return contract.Reply{}, contract.ModelError("堆栈成员不属于该组")
		}
		if err != nil {
			return contract.Reply{}, err
		}
	}
	if sourceJob != "" {
		members = []string{sourceJob}
		group["modelJobId"] = sourceJob
	}
	if err := checkStackGroupName(ctx, tx, app, id, group.String("groupName"), name); err != nil {
		return contract.Reply{}, err
	}
	group["groupName"], group["appModelId"], group["appStackId"] = name, templateID, members
	group["lastUpdateBy"], group["lastUpdateTime"] = actor, now
	if err = contract.SaveDocument(ctx, tx, contract.StackGroupFamily, id, group); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "stack.group.save", id)
	return contract.Reply{Code: "200", Data: group}, nil
}

func (s Service) saveStack(r *http.Request, in contract.Document) (contract.Reply, error) {
	app, actor := contract.AppID(r), r.Header.Get("userid")
	id := in.String("id")
	if id == "" {
		id = in.String("stackId")
	}
	manualValidation := validateStackRecord(in, false)
	if manualValidation != nil && id == "" {
		return contract.Reply{}, manualValidation
	}
	group := in.String("groupId")
	ctx := r.Context()
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	now := time.Now().Format(contract.TimeFormat)
	var stack contract.Document
	var beforeGroup string
	if id == "" {
		id = contract.UUID()
		stack = contract.Document{"stackId": id, "appId": app, "createBy": actor, "createTime": now, "runningStatus": "create"}
	} else {
		stack, err = contract.FindDocument(ctx, tx, contract.StackDataFamily, id, "stackId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			if manualValidation != nil {
				return contract.Reply{}, manualValidation
			}
			return contract.Reply{}, contract.ModelError("堆栈不存在")
		}
		if err != nil {
			return contract.Reply{}, err
		}
		beforeGroup = stack.String("groupId")
	}
	modelOrigin := stack.String("modelJobId") != "" && stack.String("modelTaskId") != ""
	if modelOrigin {
		if err := validateStackRecord(in, true); err != nil {
			return contract.Reply{}, err
		}
		if !validStackHostMetadata(in.String("hostName")) || !validStackHostMetadata(in.String("hostIp")) {
			return contract.Reply{}, contract.ModelError("堆栈主机名称或地址无效")
		}
	} else if manualValidation != nil {
		return contract.Reply{}, manualValidation
	}
	target, err := contract.FindDocument(ctx, tx, contract.StackGroupFamily, group, "groupId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.Reply{}, contract.ModelError("groupId取值时无效的")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	if !modelOrigin {
		tpl, v := target.String("appModelId"), target.String("amVersion")
		if v == "" {
			v = stack.String("amVersion")
		}
		if v == "" {
			v = in.String("amVersion")
		}
		if v != "" {
			for _, d := range []contract.Document{in, stack} {
				if d.String("appModelId") != "" && d.String("appModelId") != tpl || d.String("amVersion") != "" && d.String("amVersion") != v {
					return contract.Reply{}, contract.ModelError("成员所属模板或版本与堆栈组不符")
				}
			}
			if err = pinLegacyVersion(ctx, tx, s.ParameterEnvironment, app, tpl, v); err != nil {
				return contract.Reply{}, err
			}
			stack["appModelId"], stack["amVersion"] = tpl, v
		}
	}
	if err := checkStackEndpoint(ctx, tx, app, id, in.String("hostIp"), in.String("port")); err != nil {
		return contract.Reply{}, err
	}
	if beforeGroup != group {
		targetSource, err := stackGroupSourceJob(ctx, tx, app, target)
		if err != nil {
			return contract.Reply{}, err
		}
		if beforeGroup != "" {
			if _, err = tx.ExecContext(ctx, `UPDATE deploy_stack_groups SET payload=jsonb_set(payload,'{appStackId}',(payload->'appStackId')-$2::text)
WHERE id=$1 AND payload->>'appId'=$3 AND jsonb_typeof(payload->'appStackId')='array'
  AND coalesce(payload->>'modelJobId','')<>$2`, beforeGroup, id, app); err != nil {
				return contract.Reply{}, err
			}
		}
		if targetSource == "" {
			members, _ := target["appStackId"].([]any)
			for _, member := range members {
				if member == id {
					return contract.Reply{}, contract.ModelError("堆栈记录与分组成员登记冲突")
				}
			}
			target["appStackId"] = append(members, id)
			if err = contract.SaveDocument(ctx, tx, contract.StackGroupFamily, group, target); err != nil {
				return contract.Reply{}, err
			}
		}
	}
	if modelOrigin {
		commands, err := ModelStackCommands(in["command"])
		if err != nil {
			return contract.Reply{}, err
		}
		in["command"] = commands
		invalidateChangedStackStatus(stack, in)
	}
	setStackRecordFields(stack, in, actor, now)
	if pending := stack.String("stackConfigPendingId"); pending != "" {
		w, err := s.ReadStackConfigWork(ctx, tx, s.ParameterEnvironment, app, pending)
		if err != nil {
			return contract.Reply{}, err
		}
		if w.State == "running" && !stackConfigMemberMatches(stack, w.Order) {
			if err = s.closeStackConfig(ctx, tx, w, "fail", "堆栈成员、工作目录或配置命令已变更"); err != nil {
				return contract.Reply{}, err
			}
			delete(stack, "stackConfigPendingId")
		}
	}
	if err = contract.SaveDocument(ctx, tx, contract.StackDataFamily, id, stack); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "stack.save", id)
	return contract.Reply{Code: "200", Data: id}, nil
}

func checkStackGroupName(ctx context.Context, tx *sql.Tx, app, id, before, name string) error {
	if before == name {
		return nil
	}
	var duplicate bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_stack_groups
 WHERE payload->>'appId'=$1 AND id<>$2 AND payload->>'groupName'=$3)`, app, id, name).Scan(&duplicate)
	if err != nil {
		return err
	}
	if duplicate {
		return contract.ModelError("堆栈组名称冲突！")
	}
	return nil
}

func validateStackRecord(in contract.Document, model bool) error {
	group, address, port := in.String("groupId"), in.String("hostIp"), in.String("port")
	host := in.String("hostName")
	number, err := strconv.Atoi(port)
	_, addressErr := netip.ParseAddr(address)
	if (addressErr != nil && !model) ||
		err != nil || number < 1 || number > 65535 || group == "" || strings.TrimSpace(host) == "" {
		return contract.ModelError("堆栈主机、端口或 groupId 无效")
	}
	commands, ok := runconfig.CloudELBObjects(in["command"])
	if !ok {
		return contract.ModelError("堆栈命令须为对象数组")
	}
	for _, cmd := range commands {
		if cmd.String("type") == "config" {
			if _, _, err := StackConfigSelection(cmd.String("script"), in.String("workPath")); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkStackEndpoint(ctx context.Context, tx *sql.Tx, app, id, address, port string) error {
	var duplicate bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_stack_entries
 WHERE payload->>'appId'=$1 AND id<>$2 AND payload->>'hostIp'=$3 AND payload->>'port'=$4)`, app, id, address, port).Scan(&duplicate)
	if err != nil {
		return err
	}
	if duplicate {
		return contract.ModelError("hostIp+port+appid已经存在对应运维数据")
	}
	return nil
}

func setStackRecordFields(stack, in contract.Document, actor, now string) {
	for _, key := range []string{"hostIp", "port", "groupId", "hostName", "processRule", "workPath", "runUser", "logPath"} {
		stack[key] = in.String(key)
	}
	delete(stack, "pluginType")
	stack["command"], stack["lastUpdateBy"], stack["lastUpdateTime"] = in["command"], actor, now
}

func (s Service) queryStackGroups(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.listStacks(r, in, contract.StackGroupFamily, "groupId", []string{"groupId", "appModelId"}, []string{"groupName"})
}

func (s Service) queryStacks(r *http.Request, in contract.Document) (contract.Reply, error) {
	if in.String("groupId") == "" {
		return contract.Reply{}, contract.ModelError("groupId不能为空")
	}
	return s.listStacks(r, in, contract.StackDataFamily, "stackId", []string{"groupId", "stackId", "port"}, []string{"hostName", "hostIp"})
}

func (s Service) queryStackLog(r *http.Request, in contract.Document) (contract.Reply, error) {
	if in.String("stackId") == "" {
		return contract.Reply{}, contract.ModelError("stackId不能为空")
	}
	if selected := in.String("stackLogId"); selected != "" {
		in["logId"] = selected
	}
	if err := s.refreshStackConfig(r.Context(), contract.AppID(r), in.String("stackId"), in.String("logId")); err != nil {
		return contract.Reply{}, err
	}
	if err := s.refreshStackStatus(r.Context(), contract.AppID(r), in.String("stackId"), in.String("logId")); err != nil {
		return contract.Reply{}, err
	}
	if err := s.RefreshStackScript(r.Context(), contract.AppID(r), in.String("stackId"), in.String("logId")); err != nil {
		return contract.Reply{}, err
	}
	return s.listStacks(r, in, contract.StackLogFamily, "logId", []string{"stackId", "logId"}, nil)
}

func (s Service) listStacks(r *http.Request, in contract.Document, family, idKey string, exact, partial []string) (contract.Reply, error) {
	page, size, err := contract.Pagination(in)
	if err != nil {
		return contract.Reply{}, err
	}
	table, hasFamily := contract.TableForFamily(family)
	var args []any
	var query string
	if hasFamily {
		args = []any{family, contract.AppID(r)}
		query = `SELECT id,payload FROM ` + table + ` WHERE family=$1 AND payload->>'appId'=$2`
	} else {
		args = []any{contract.AppID(r)}
		query = `SELECT id,payload FROM ` + table + ` WHERE payload->>'appId'=$1`
	}
	for _, field := range exact {
		value := in.String(field)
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
		if value := in.String(field); value != "" {
			args = append(args, value)
			query += " AND strpos(payload->>'" + field + "',$" + strconv.Itoa(len(args)) + ")>0"
		}
	}
	query += " ORDER BY payload->>'lastUpdateTime' DESC NULLS LAST,seq DESC"
	if page > 0 {
		query += " LIMIT $" + strconv.Itoa(len(args)+1) + " OFFSET $" + strconv.Itoa(len(args)+2)
		args = append(args, size, (page-1)*size)
	}
	rows, err := s.DB.QueryContext(r.Context(), query, args...)
	if err != nil {
		return contract.Reply{}, err
	}
	docs, err := contract.ReadDocuments(rows, idKey)
	if err == nil {
		err = rows.Err()
	}
	if family == contract.StackDataFamily {
		for _, row := range docs {
			delete(row, "opsCheck")
			delete(row, "stackConfigPendingId")
			delete(row, "stackStatusPendingId")
			delete(row, "stackStatusPrevious")
		}
	}
	return contract.Reply{Code: "200", Data: docs}, err
}

func (s Service) deleteStackGroup(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.deleteStacks(r, in, contract.StackGroupFamily)
}

func (s Service) deleteStack(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.deleteStacks(r, in, contract.StackDataFamily)
}

func (s Service) deleteStacks(r *http.Request, in contract.Document, family string) (contract.Reply, error) {
	raw, _ := in["ids"].([]any)
	if len(raw) == 0 {
		return contract.Reply{}, contract.ModelError("ids列表不能为空！")
	}
	ids, err := contract.DocumentIDs(raw)
	if err != nil {
		return contract.Reply{}, err
	}
	ctx, app := r.Context(), contract.AppID(r)
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	manualGroups := make([]string, 0, len(ids))
	for _, id := range ids {
		row, err := contract.FindDocument(ctx, tx, family, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return contract.Reply{}, contract.ModelError("堆栈或堆栈组不存在")
		} else if err != nil {
			return contract.Reply{}, err
		}
		if family == contract.StackDataFamily && row.String("stackConfigPendingId") != "" {
			w, e := s.ReadStackConfigWork(ctx, tx, s.ParameterEnvironment, app, row.String("stackConfigPendingId"))
			if e != nil {
				return contract.Reply{}, e
			}
			if e = s.closeStackConfig(ctx, tx, w, "fail", "堆栈成员已删除"); e != nil {
				return contract.Reply{}, e
			}
		}
		if family == contract.StackGroupFamily {
			row["groupId"] = id
			source, err := stackGroupSourceJob(ctx, tx, app, row)
			if err != nil {
				return contract.Reply{}, err
			}
			if source == "" {
				manualGroups = append(manualGroups, id)
			}
		}
	}
	if family == contract.StackGroupFamily {
		var hasMembers bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_stack_entries WHERE payload->>'appId'=$1 AND payload->>'groupId'=ANY($2))`, app, pq.Array(manualGroups)).Scan(&hasMembers); err != nil {
			return contract.Reply{}, err
		}
		if hasMembers {
			return contract.Reply{}, contract.ModelError("请先删除分组内的堆栈")
		}
	} else {
		if _, err = tx.ExecContext(ctx, `UPDATE deploy_stack_groups
SET payload=jsonb_set(payload,'{appStackId}',(payload->'appStackId')-$2::text[])
WHERE payload->>'appId'=$1 AND jsonb_typeof(payload->'appStackId')='array' AND (payload->'appStackId') ?| $2 AND coalesce(payload->>'modelJobId','')<>ALL($2)`, app, pq.Array(ids)); err != nil {
			return contract.Reply{}, err
		}
	}
	table, hasFamily := contract.TableForFamily(family)
	if hasFamily {
		_, err = tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE family=$1 AND payload->>'appId'=$2 AND id=ANY($3)`, family, app, pq.Array(ids))
	} else {
		_, err = tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE payload->>'appId'=$1 AND id=ANY($2)`, app, pq.Array(ids))
	}
	if err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "stack.delete", strings.Join(ids, ","))
	return contract.Reply{Code: "200"}, nil
}
