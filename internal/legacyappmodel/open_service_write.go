package legacyappmodel

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

func (s service) saveOpenService(r *http.Request, in document) (reply, error) {
	name, code := strings.TrimSpace(in.string("serverName")), strings.TrimSpace(in.string("serverCode"))
	modelID := in.string("appModelID")
	if name == "" || len(name) > 255 || !groupKey.MatchString(code) || len(code) > 128 || modelID == "" || len(modelID) > 255 {
		return reply{}, modelError("服务名称、编码或应用模板标识无效")
	}
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	if _, err = findDocument(ctx, tx, modelFamily, modelID, "amId", app, true); errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("服务绑定的应用模板不存在或不可访问")
	}
	if err != nil {
		return reply{}, err
	}
	configID := in.string("configID")
	if configID != "" && !strings.EqualFold(configID, "global") {
		var valid bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM legacy_config_center_docs
 WHERE kind='ops_configlabel_t' AND id=$1 AND payload->>'appId'=$2)`, configID, app).Scan(&valid); err != nil {
			return reply{}, err
		}
		if !valid {
			return reply{}, modelError("服务绑定的配置标签不存在或不可访问")
		}
	}
	machine := objectField(in, "machineInfo")
	if in["machineInfo"] != nil && machine == nil {
		return reply{}, modelError("云主机配置必须为对象")
	}
	accounts := []document{}
	if in["accountInfo"] != nil {
		values, ok := in["accountInfo"].([]any)
		if !ok || len(values) > 100 {
			return reply{}, modelError("云连接账号信息须为数组，最多 100 项")
		}
		for _, profile := range in.objects("accountInfo") {
			if profile == nil {
				return reply{}, modelError("云连接账号信息必须为对象")
			}
			accounts = append(accounts, publicOpenServiceProfile(profile))
		}
	}
	now := time.Now().Format(timeFormat)
	id := in.string("modeId")
	row := document{}
	if id != "" {
		row, err = findDocument(ctx, tx, openServiceFamily, id, "modeId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("服务模板不存在或不可编辑")
		}
		if err != nil {
			return reply{}, err
		}
	} else {
		id = uuid()
		row["modeId"], row["appId"], row["createBy"], row["createTime"] = id, app, actor, now
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND id<>$3 AND payload->>'serverCode'=$4)`,
		openServiceFamily, app, id, code).Scan(&duplicate); err != nil {
		return reply{}, err
	}
	if duplicate {
		return reply{}, modelError("已有相同编码的服务模板")
	}
	row["serverName"], row["serverCode"], row["appModelID"], row["configID"] = name, code, modelID, configID
	row["lastUpdateBy"], row["lastUpdateTime"] = actor, now
	machineInfo := publicOpenServiceProfile(machine)
	if raw := objectField(machine, "value"); raw != nil {
		machineInfo["value"] = privateOrderMachineAttrs(raw)
	}
	row["machineInfo"], row["accountInfo"] = machineInfo, accounts
	if err := saveDocument(ctx, tx, openServiceFamily, id, row); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "openservice.save", id)
	return reply{Code: "200", Data: row}, nil
}

func (s service) deleteOpenService(r *http.Request, in document) (reply, error) {
	id := fieldAlias(in, "modeId", "id")
	if id == "" || len(id) > 255 {
		return reply{}, modelError("服务模板标识不能为空或超长")
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	row, err := findDocument(ctx, tx, openServiceFamily, id, "modeId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("服务模板不存在或不可删除")
	}
	if err != nil {
		return reply{}, err
	}
	var inUse bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family='op_service_t' AND payload->>'appId'=$1
 AND (payload->>'modeId'=$2 OR payload->>'serverCode'=$3)
 AND lower(coalesce(payload->>'status','')) IN ('running','create','pending'))`,
		app, id, row.string("serverCode")).Scan(&inUse); err != nil {
		return reply{}, err
	}
	if inUse {
		return reply{}, modelError("仍有运行中的开通任务引用此服务模板")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, openServiceFamily, id, app); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "openservice.delete", id)
	return reply{Code: "200"}, nil
}
