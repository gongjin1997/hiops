package legacyagent

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
)

var agentTable = table{name: "ap_agent_t", label: "agent", idError: "节点id不能为空！", accessError: "未找到此节点或无权限操作此节点"}

type relation struct {
	name, sourceColumn, targetColumn, request, label string
	source, target                                   table
}

var (
	groupAgents     = relation{"ap_hostgroup_agent_t", "host_group_id", "agent_id", "agentIds", "hostGroup-agent", groups, agentTable}
	businessPlugins = relation{"ap_business_plugin_t", "business_id", "plugin_id", "pluginIds", "business-plugin", business, plugins}
)

func (s Service) queryDirectory(r *http.Request, t table, in doc) (doc, error) {
	data, page, err := t.list(r, s.db, in)
	if err != nil {
		return fail("query " + t.label + " fail!"), nil
	}
	if t.name == logs.name {
		if err := s.attachCMDBReportReceipts(r, data); err != nil {
			return nil, err
		}
	}
	out := success(data)
	out["pageInfo"] = page
	return out, nil
}

func (s Service) saveHostGroup(r *http.Request, in doc) (doc, error) {
	if txt(in["name"]) == "" {
		return fail("主机组名称不能为空"), nil
	}
	out, err := groups.write(r, s.db, in, 0)
	if duplicate(err) {
		return fail("主机组名称不能重复"), nil
	}
	if err != nil {
		return fail("save host group fail!"), nil
	}
	return success(out), nil
}

func (s Service) queryRelated(r *http.Request, x relation, in doc) (doc, error) {
	data, page, err := x.source.list(r, s.db, in)
	if err != nil {
		return fail("query " + x.source.label + " fail!"), nil
	}
	key, fs := "plugins", plugins.allFields()
	if x.target.name == agentTable.name {
		key, fs = "agents", fields
	}
	for _, item := range data {
		list, err := s.relationTargets(r, x, num(item[x.source.idKey()]), fs)
		if err != nil {
			return fail("query " + x.source.label + " fail!"), nil
		}
		item[key] = list
	}
	out := success(data)
	out["pageInfo"] = page
	return out, nil
}

func (s Service) relationTargets(r *http.Request, x relation, sourceID int, fs []field) ([]doc, error) {
	rows, err := s.db.QueryContext(r.Context(), "SELECT "+docColumns(fs, "t.")+
		" FROM "+x.name+" r JOIN "+x.target.name+" t ON t.id=r."+x.targetColumn+
		" WHERE r.app_id=$1 AND r."+x.sourceColumn+"=$2 AND t.app_id=$1 ORDER BY r.id", app(r), sourceID)
	if err != nil {
		return nil, err
	}
	return readDocs(rows, fs)
}

func (s Service) changeRelation(r *http.Request, x relation, in doc, add bool) (doc, error) {
	sourceID := num(in[x.source.idKey()])
	if sourceID == 0 {
		return fail(x.source.idError), nil
	}
	ids := array(in[x.request])
	if len(ids) == 0 {
		return fail("请求参数" + x.request + "不能为空！"), nil
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var exists int
	err = tx.QueryRowContext(ctx, "SELECT id FROM "+x.source.name+" WHERE id=$1 AND app_id=$2 FOR UPDATE", sourceID, app(r)).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return tableDenied(x.source, sourceID), nil
	}
	if err != nil {
		return nil, err
	}
	data := []doc{}
	for _, raw := range ids {
		targetID := num(raw)
		if add {
			err = tx.QueryRowContext(ctx, "SELECT id FROM "+x.target.name+" WHERE id=$1 AND app_id=$2 FOR KEY SHARE", targetID, app(r)).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				return tableDenied(x.target, targetID), nil
			}
			if err != nil {
				return nil, err
			}
			fs := []field{{"id", "id"}, {x.sourceColumn, x.source.idKey()}, {x.targetColumn, x.target.idKey()},
				{"app_id", "appId"}, {"created_by", "createdBy"}, {"created_date", "createdDate"}}
			item, err := scanFields(tx.QueryRowContext(ctx,
				"INSERT INTO "+x.name+"("+x.sourceColumn+","+x.targetColumn+",app_id,created_by,created_date) VALUES($1,$2,$3,$4,now()) ON CONFLICT DO NOTHING RETURNING "+docColumns(fs, ""),
				sourceID, targetID, app(r), actor(r)), fs)
			if errors.Is(err, sql.ErrNoRows) {
				return fail(fmt.Sprintf("当前关系已存在，%s = %d", x.target.idKey(), targetID)), nil
			}
			if err != nil {
				return nil, err
			}
			data = append(data, item)
		} else {
			err = tx.QueryRowContext(ctx, "DELETE FROM "+x.name+" WHERE "+x.sourceColumn+"=$1 AND "+x.targetColumn+
				"=$2 AND app_id=$3 RETURNING id", sourceID, targetID, app(r)).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				return fail(fmt.Sprintf("无法删除此数据: %s = %d, %s = %d", x.source.idKey(), sourceID, x.target.idKey(), targetID)), nil
			}
			if err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if add {
		return success(data), nil
	}
	return success("delete " + x.label + " connection data success"), nil
}

func (s Service) deleteAgent(r *http.Request, in doc) (doc, error) {
	raw := in["agentId"]
	if num(raw) == 0 {
		return fail("节点id不能为空！"), nil
	}
	return s.batchDeleteAgents(r, doc{"agentIds": []any{raw}})
}

func (s Service) batchDeleteAgents(r *http.Request, in doc) (doc, error) {
	ids := array(in["agentIds"])
	if len(ids) == 0 {
		return fail("节点数组agentIds不能为空！"), nil
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, raw := range ids {
		id := num(raw)
		if raw == nil {
			return fail("节点数组中存在空元素！"), nil
		}
		if id == 0 {
			return fail("节点数组元素不合法: " + txt(raw)), nil
		}
		var deleted int
		err := tx.QueryRowContext(r.Context(), "DELETE FROM ap_agent_t WHERE app_id=$1 AND id=$2 RETURNING id", app(r), id).Scan(&deleted)
		if errors.Is(err, sql.ErrNoRows) {
			return fail(fmt.Sprintf("未找到此节点: id = %d", id)), nil
		}
		if err != nil {
			return fail("delete agent fail!"), nil
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return message("delete agent success"), nil
}

func (s Service) saveBusiness(r *http.Request, in doc) (doc, error) {
	if txt(in["name"]) == "" {
		return fail("模型名称不能为空"), nil
	}
	return s.directorySave(r, business, in)
}

func (s Service) writePlugin(r *http.Request, in doc, update bool) (doc, error) {
	if !update && (txt(in["name"]) == "" || txt(in["processName"]) == "") {
		return fail("模型名称和进程名称均不能为空！"), nil
	}
	if update && txt(in["processName"]) == "" {
		return fail("进程名称不能为空！"), nil
	}
	for _, key := range []string{"execInstall", "execUninstall", "execReinstall", "execRestart", "execStop"} {
		if txt(in[key]) == "" {
			return fail("安装/卸载/重装/重启/终止脚本均不能为空！"), nil
		}
	}
	if !update {
		return s.directorySave(r, plugins, in)
	}
	id := num(in["pluginId"])
	if id == 0 {
		return fail(plugins.idError), nil
	}
	current, err := plugins.row(r, s.db, id)
	if errors.Is(err, sql.ErrNoRows) {
		return tableDenied(plugins, id), nil
	}
	if err != nil {
		return nil, err
	}
	if in["name"] != nil && txt(in["name"]) != txt(current["name"]) {
		return fail("不能修改插件模型的名称！"), nil
	}
	return s.directoryUpdate(r, plugins, in)
}
