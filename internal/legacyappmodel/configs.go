package legacyappmodel

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"

	"liveops/internal/legacysystem"
)

func (s service) registerConfigQueries(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+DeployPrefix+"/queryConfigs", access(s.handle(s.queryDeploymentConfigs)))
	mux.Handle("POST "+DeployPrefix+"/queryGroup", access(s.handle(s.queryDeploymentConfigGroups)))
	mux.Handle("POST "+StackPrefix+"/querAppConfig", access(s.handle(s.queryStackConfigs)))
}

func (s service) queryDeploymentConfigs(r *http.Request, in document) (reply, error) {
	mode := strings.ToLower(in.string("queryType"))
	if mode == "" {
		return reply{}, modelError("请求参数queryType不能为空!")
	}
	if mode != "all" && mode != "labels" && mode != "configs" {
		return reply{}, modelError("请求参数queryType取值不正确(queryType取值: All/labels/configs)!")
	}
	ids := in.string("confId")
	if ids == "" {
		ids = in.string("labels")
	}
	if mode == "configs" && ids == "" {
		return reply{}, modelError("查询标签下配置时, labels参数不能为空!")
	}
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	app := appID(r)
	rows, err := tx.QueryContext(r.Context(), `SELECT id,payload FROM legacy_config_center_docs 
WHERE kind='ops_configlabel_t' AND payload->>'appId'=$1
 AND ($2='' OR id=ANY(string_to_array($2,',')) OR payload->>'labelName'=ANY(string_to_array($2,',')))
 AND ($3='' OR strpos(payload->>'labelName',$3)>0) AND ($4='' OR strpos(payload->>'attribute',$4)>0)
 AND ($5='' OR strpos(payload->>'appId',$5)>0)
 ORDER BY payload->>'lastUpdatedDate' DESC NULLS LAST,sequence DESC`, app, ids, in.string("labelName1"), in.string("attribute"), in.string("appId"))
	if err != nil {
		return reply{}, err
	}
	labels, err := readDocuments(rows, "confId")
	if err != nil {
		return reply{}, err
	}
	for _, label := range labels {
		delete(label, "configs")
		if mode == "labels" {
			continue
		}
		values, err := tx.QueryContext(r.Context(), `SELECT id,payload FROM legacy_config_center_docs
WHERE kind='ops_configparams_t' AND payload->>'confId'=$1 ORDER BY payload->>'createdDate' DESC NULLS LAST,sequence DESC`, label.string("confId"))
		if err != nil {
			return reply{}, err
		}
		configs, err := readDocuments(values, "paramsId")
		if err != nil {
			return reply{}, err
		}
		for _, cfg := range configs {
			if cfg.string("type") == "pwd" {
				cfg["value"] = ""
			}
		}
		label["configs"] = configs
	}
	return reply{Code: "200", Data: labels}, tx.Commit()
}

func (s service) queryDeploymentConfigGroups(r *http.Request, in document) (reply, error) {
	kind := in.string("type")
	if kind == "" {
		return reply{}, modelError("请求参数type不能为空!")
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT id,payload FROM legacy_config_center_docs
WHERE kind='ops_configgrouplabel_t' AND payload->>'appId'=$1 AND payload->>'type'=$2
ORDER BY payload->>'createdDate' DESC NULLS LAST,sequence DESC`, appID(r), kind)
	if err != nil {
		return reply{}, err
	}
	groups, err := readDocuments(rows, "groupId")
	if err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Fields: document{"group": groups}}, nil
}

func (s service) queryStackConfigs(r *http.Request, in document) (reply, error) {
	// Explicit label queries are also used by older Go clients. The published
	// stack editor sends file filters (or an empty object) and reads data.list.
	mode := in.string("queryType")
	if mode == "" {
		mode = in.string("operationType")
	}
	fileFilters := in.string("groupName") != "" || in.string("fileName") != "" || in.string("confDesc") != ""
	labelFilters := in.string("labels") != "" || in.string("labelName1") != "" || in.string("attribute") != ""
	if mode == "" && labelFilters && !fileFilters {
		mode = "all"
	}
	if mode != "" && !(strings.EqualFold(mode, "all") && fileFilters) {
		in["queryType"] = mode
		return s.queryDeploymentConfigs(r, in)
	}
	page, size := int64(1), int64(10)
	for k, out := range map[string]*int64{"pageNum": &page, "pageSize": &size} {
		raw := in.string(k)
		if raw == "" {
			if in[k] != nil {
				return reply{}, modelError("分页参数错误")
			}
			continue
		}
		value, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || value < 1 {
			return reply{}, modelError("分页参数错误")
		}
		*out = value
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	withText := false
	if s.authorizeStackConfigText != nil {
		withText, err = s.authorizeStackConfigText(r, tx)
		if err != nil {
			return reply{}, err
		}
	}
	filters := map[string]string{"confId": in.string("confId"), "groupName": in.string("groupName"), "fileName": in.string("fileName"), "confDesc": in.string("confDesc")}
	data, err := legacysystem.ListAppConfigFiles(ctx, tx, app, s.credentialKey, filters, page, size, withText)
	if err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Fields: document{"status": "0000", "message": "", "data": data}}, tx.Commit()
}
