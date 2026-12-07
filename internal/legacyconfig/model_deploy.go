package legacyconfig

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// ModelDeploySchema preserves the application-scoped model deployment records.
const ModelDeploySchema = `
CREATE TABLE config_model_deploy (
    id varchar(64) NOT NULL,
    model_id varchar(64),
    name varchar(255),
    version varchar(64),
    source varchar(64),
    app_id varchar(64),
    deploy_result text,
    dialing_result text,
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp,
    description varchar(255),
    CONSTRAINT config_model_deploy_pkey PRIMARY KEY (id)
) ;
CREATE INDEX config_model_deploy_app_updated ON config_model_deploy(app_id,last_updated_time DESC,id);
CREATE INDEX config_model_deploy_app_model ON config_model_deploy(app_id,model_id);
`

func (s service) listModelDeployments(r *http.Request) response {
	app, problem := appID(r)
	if problem != nil {
		return *problem
	}
	query := r.URL.Query()
	page, e := strconv.Atoi(query.Get("pageNum"))
	if e != nil || page < 1 || page > 1000000 {
		return fail("pageNum参数不合法")
	}
	size, e := strconv.Atoi(query.Get("pageSize"))
	if e != nil || size < 1 || size > 10000 {
		return fail("pageSize参数不合法")
	}
	filters := []string{"app_id=$1"}
	args := []any{app}
	for _, item := range []struct{ key, column string }{
		{"modelId", "model_id"}, {"name", "name"}, {"version", "version"}, {"source", "source"},
	} {
		if candidate := query.Get(item.key); candidate != "" {
			args = append(args, candidate)
			filters = append(filters, fmt.Sprintf("%s=$%d", item.column, len(args)))
		}
	}
	if keyword := query.Get("keyword"); keyword != "" {
		args = append(args, keyword)
		filters = append(filters, fmt.Sprintf("(strpos(coalesce(name,''),$%[1]d)>0 OR strpos(coalesce(version,''),$%[1]d)>0)", len(args)))
	}
	where := " WHERE " + strings.Join(filters, " AND ")
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return databaseFailure()
	}
	defer tx.Rollback()
	var total int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM config_model_deploy"+where, args...).Scan(&total); err != nil {
		return databaseFailure()
	}
	args = append(args, size, (page-1)*size)
	rows, err := modelRows(ctx, tx, "SELECT to_jsonb(d) FROM config_model_deploy d"+where+
		fmt.Sprintf(" ORDER BY last_updated_time DESC NULLS LAST,id LIMIT $%d OFFSET $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return databaseFailure()
	}
	for i, row := range rows {
		rows[i] = modelWire(row)
	}
	if err := tx.Commit(); err != nil {
		return databaseFailure()
	}
	return success(modelObject{"list": rows, "pageNum": page, "pageSize": size, "total": total, "totalPage": (total + size - 1) / size})
}

func (s service) modelDeploymentLog(r *http.Request) response {
	app, problem := appID(r)
	if problem != nil {
		return *problem
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		return fail("id不能为空")
	}
	ctx := r.Context()
	models, err := modelRows(ctx, s.db, "SELECT to_jsonb(d) FROM config_model_deploy d WHERE id=$1 AND app_id=$2", id, app)
	if err != nil {
		return databaseFailure()
	}
	if len(models) == 0 {
		return legacyError("部署记录不存在")
	}
	deployment := models[0]
	var result struct {
		Callback struct {
			Provider  string `json:"provider"`
			ID        string `json:"id"`
			Previous  int64  `json:"stackPrevUpdateTime"`
			ReleaseID string `json:"releaseId"`
		} `json:"callbackParameter"`
	}
	serialized := modelAttr(deployment, "deploy_result")
	project := r.PathValue("project")
	if json.Unmarshal([]byte(serialized), &result) != nil {
		return legacyError("原 IaC 部署回执需要配置发布提供方")
	}
	if result.Callback.ID != "" && result.Callback.Provider != "liveops" {
		state, err := s.refreshModelIaC(ctx, result.Callback.ID, result.Callback.Previous)
		if err != nil {
			return legacyError("IaC 堆栈刷新失败")
		}
		return success(modelObject{"modelDeployResult": modelWire(deployment), "templateDeployResult": state})
	}
	if result.Callback.Provider != "liveops" || result.Callback.ReleaseID == "" || project == "" {
		return legacyError("原 IaC 部署回执需要配置发布提供方")
	}
	var release, state string
	err = s.db.QueryRowContext(ctx, "SELECT id,status FROM relay_releases WHERE id=$1 AND project_id=$2",
		result.Callback.ReleaseID, project).Scan(&release, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return legacyError("未找到当前环境的发布回执")
	}
	if err != nil {
		return databaseFailure()
	}
	return success(modelObject{
		"modelDeployResult":    modelWire(deployment),
		"templateDeployResult": modelObject{"id": release, "status": state},
	})
}
