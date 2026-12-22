package model

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"

	"hiops/internal/configcenter"

	"hiops/internal/deploy/contract"
)

func (s Service) RegisterConfigQueries(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+contract.DeployPrefix+"/queryConfigs", access(s.Handle(s.queryDeploymentConfigs)))
	mux.Handle("POST "+contract.DeployPrefix+"/queryGroup", access(s.Handle(s.queryDeploymentConfigGroups)))
	mux.Handle("POST "+contract.StackPrefix+"/queryAppConfig", access(s.Handle(s.queryStackConfigs)))
}

func (s Service) queryDeploymentConfigs(r *http.Request, in contract.Document) (contract.Reply, error) {
	mode := strings.ToLower(in.String("queryType"))
	if mode == "" {
		return contract.Reply{}, contract.ModelError("请求参数queryType不能为空!")
	}
	if mode != "all" && mode != "labels" && mode != "configs" {
		return contract.Reply{}, contract.ModelError("请求参数queryType取值不正确(queryType取值: All/labels/configs)!")
	}
	ids := in.String("confId")
	if ids == "" {
		ids = in.String("labels")
	}
	if mode == "configs" && ids == "" {
		return contract.Reply{}, contract.ModelError("查询标签下配置时, labels参数不能为空!")
	}
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	app := contract.AppID(r)
	rows, err := tx.QueryContext(r.Context(), `SELECT id,payload FROM config_labels
WHERE payload->>'appId'=$1
 AND ($2='' OR id=ANY(string_to_array($2,',')) OR payload->>'labelName'=ANY(string_to_array($2,',')))
 AND ($3='' OR strpos(payload->>'labelName',$3)>0) AND ($4='' OR strpos(payload->>'attribute',$4)>0)
 AND ($5='' OR strpos(payload->>'appId',$5)>0)
 ORDER BY payload->>'lastUpdatedDate' DESC NULLS LAST,sequence DESC`, app, ids, in.String("labelName1"), in.String("attribute"), in.String("appId"))
	if err != nil {
		return contract.Reply{}, err
	}
	labels, err := contract.ReadDocuments(rows, "confId")
	if err != nil {
		return contract.Reply{}, err
	}
	if err := rows.Err(); err != nil {
		return contract.Reply{}, err
	}
	for _, label := range labels {
		delete(label, "configs")
		if mode == "labels" {
			continue
		}
		values, err := tx.QueryContext(r.Context(), `SELECT id,payload FROM config_items
WHERE payload->>'confId'=$1 ORDER BY payload->>'createdDate' DESC NULLS LAST,sequence DESC`, label.String("confId"))
		if err != nil {
			return contract.Reply{}, err
		}
		configs, err := contract.ReadDocuments(values, "paramsId")
		if err != nil {
			return contract.Reply{}, err
		}
		if err := values.Err(); err != nil {
			return contract.Reply{}, err
		}
		for _, cfg := range configs {
			if cfg.String("type") == "pwd" {
				cfg["value"] = ""
			}
		}
		label["configs"] = configs
	}
	return contract.Reply{Code: "200", Data: labels}, tx.Commit()
}

func (s Service) queryDeploymentConfigGroups(r *http.Request, in contract.Document) (contract.Reply, error) {
	kind := in.String("type")
	if kind == "" {
		return contract.Reply{}, contract.ModelError("请求参数type不能为空!")
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT id,payload FROM config_label_groups
WHERE payload->>'appId'=$1 AND payload->>'type'=$2
ORDER BY payload->>'createdDate' DESC NULLS LAST,sequence DESC`, contract.AppID(r), kind)
	if err != nil {
		return contract.Reply{}, err
	}
	groups, err := contract.ReadDocuments(rows, "groupId")
	if err != nil {
		return contract.Reply{}, err
	}
	if err := rows.Err(); err != nil {
		return contract.Reply{}, err
	}
	return contract.Reply{Code: "200", Fields: contract.Document{"group": groups}}, nil
}

func (s Service) queryStackConfigs(r *http.Request, in contract.Document) (contract.Reply, error) {
	// Explicit label queries are also used by older Go clients. The published
	// stack editor sends file filters (or an empty object) and reads data.list.
	mode := in.String("queryType")
	if mode == "" {
		mode = in.String("operationType")
	}
	fileFilters := in.String("groupName") != "" || in.String("fileName") != "" || in.String("confDesc") != ""
	labelFilters := in.String("labels") != "" || in.String("labelName1") != "" || in.String("attribute") != ""
	if mode == "" && labelFilters && !fileFilters {
		mode = "all"
	}
	if mode != "" && !(strings.EqualFold(mode, "all") && fileFilters) {
		in["queryType"] = mode
		return s.queryDeploymentConfigs(r, in)
	}
	page, size := int64(1), int64(10)
	for k, out := range map[string]*int64{"pageNum": &page, "pageSize": &size} {
		raw := in.String(k)
		if raw == "" {
			if in[k] != nil {
				return contract.Reply{}, contract.ModelError("分页参数错误")
			}
			continue
		}
		value, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || value < 1 {
			return contract.Reply{}, contract.ModelError("分页参数错误")
		}
		*out = value
	}
	ctx, app := r.Context(), contract.AppID(r)
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	withText := false
	if s.AuthorizeStackConfigText != nil {
		withText, err = s.AuthorizeStackConfigText(r, tx)
		if err != nil {
			return contract.Reply{}, err
		}
	}
	filters := map[string]string{"confId": in.String("confId"), "groupName": in.String("groupName"), "fileName": in.String("fileName"), "confDesc": in.String("confDesc")}
	data, err := configcenter.ListAppConfigFiles(ctx, tx, app, s.CredentialKey, filters, page, size, withText)
	if err != nil {
		return contract.Reply{}, err
	}
	return contract.Reply{Code: "200", Fields: contract.Document{"status": "0000", "message": "", "data": data}}, tx.Commit()
}
