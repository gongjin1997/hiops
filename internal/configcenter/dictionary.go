package configcenter

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"
	"hiops/internal/httpx"
)

const DictionaryPath = httpx.LegacyPrefix + "/system/api/dictionary"

//go:embed dictionary.sql
var DictionarySchema string

const DictionaryProjection = `jsonb_strip_nulls(jsonb_build_object(
 'dicId',dic_id,'dicName',dic_name,'dicCode',dic_code,'dicParentCode',dic_parent_code,'dicOrderNum',dic_order_num,'dicDesc',dic_desc,
 'dicExtValue1',dic_ext_value1,'dicExtValue2',dic_ext_value2,'dicExtValue3',dic_ext_value3,'dicExtValue4',dic_ext_value4,
 'dicRemark',dic_remark,'createdBy',created_by,'lastUpdatedBy',last_updated_by,
 'createdDate',to_char(created_date AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD HH24:MI:SS'),
 'lastUpdatedDate',to_char(last_updated_date AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD HH24:MI:SS')))`

var dictCode = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,32}$`)
var dictName = regexp.MustCompile(`^[一-龥a-zA-Z0-9_.-]{1,32}$`)

type dictInput struct {
	ID     int64   `json:"dicId"`
	Code   string  `json:"dicCode"`
	Name   string  `json:"dicName"`
	Parent string  `json:"dicParentCode"`
	Order  *int    `json:"dicOrderNum"`
	Desc   *string `json:"dicDesc"`
	Value1 *string `json:"dicExtValue1"`
	Value2 *string `json:"dicExtValue2"`
	Value3 *string `json:"dicExtValue3"`
	Value4 *string `json:"dicExtValue4"`
	Remark *string `json:"dicRemark"`
}

func (in *dictInput) validate() string {
	if !dictCode.MatchString(in.Code) || in.Code == "0" {
		return "编码需为 1 到 32 位英文、数字、点、下划线或短横线，并与根标识区分"
	}
	if !dictName.MatchString(in.Name) {
		return "名称需为 1 到 32 位中文、英文、数字、点、下划线或短横线"
	}
	if in.Parent == "" {
		in.Parent = "0"
	}
	for _, v := range []*string{in.Value1, in.Value2, in.Value3, in.Value4, in.Remark} {
		if v != nil && utf8.RuneCountInString(*v) > 512 {
			return "扩展字段或备注过长"
		}
	}
	if in.Desc != nil && utf8.RuneCountInString(*in.Desc) > 2048 {
		return "说明过长"
	}
	return ""
}

func (s systemConfigService) dictionary(w http.ResponseWriter, r *http.Request) {
	v, ok := s.authorize(w, r, false)
	if !ok {
		return
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		p, ok := httpx.SystemPage(r, true)
		if !ok {
			httpx.SystemResult(w, httpx.SystemFailure("分页参数错误"), nil)
			return
		}
		q := r.URL.Query()
		const src = `FROM sys_data_dictionary_t
  WHERE ($1='' OR dic_parent_code=$1) AND ($2='' OR dic_code=$2) AND ($3='' OR dic_name ~ $3 OR dic_code ~ $3)`
		res, err := httpx.SystemList(r.Context(), s.db, p, DictionaryProjection, src, "created_date DESC,dic_id", q.Get("dicParentCode"), q.Get("dicCode"), q.Get("keyword"))
		httpx.SystemResult(w, res, err)
		return
	}
	if v.Role != "admin" {
		w.WriteHeader(http.StatusForbidden)
		httpx.SystemResult(w, httpx.SystemFailure("需要环境管理员权限"), nil)
		return
	}
	var res httpx.JSONMap
	var err error
	if r.Method == "DELETE" {
		var in struct {
			ID int64 `json:"id"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.ID < 1 {
			httpx.SystemResult(w, httpx.SystemFailure("字典编号无效"), nil)
			return
		}
		res, err = s.changeDictionary(r, v, dictInput{ID: in.ID})
	} else {
		var in dictInput
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			httpx.SystemResult(w, httpx.SystemFailure("字典内容无效"), nil)
			return
		}
		if invalid := in.validate(); invalid != "" {
			httpx.SystemResult(w, httpx.SystemFailure(invalid), nil)
			return
		}
		res, err = s.changeDictionary(r, v, in)
	}
	httpx.SystemResult(w, res, err)
}

func dictionaryItem(row *sql.Row) (json.RawMessage, error) {
	var raw json.RawMessage
	err := row.Scan(&raw)
	return raw, err
}

func (s systemConfigService) changeDictionary(r *http.Request, v httpx.PortalViewer, in dictInput) (httpx.JSONMap, error) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Verify name, parent and subtree against the same committed dictionary.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(current_schema()||':dictionary',0))`); err != nil {
		return nil, err
	}
	result := httpx.JSONMap{"status": "0000", "message": "Success"}
	target := in.Code
	switch r.Method {
	case "POST":
		var duplicateCode, duplicateName, validParent bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sys_data_dictionary_t WHERE dic_code=$1),
  EXISTS(SELECT 1 FROM sys_data_dictionary_t WHERE dic_name=$2),
  $3='0' OR EXISTS(SELECT 1 FROM sys_data_dictionary_t WHERE dic_code=$3)`, in.Code, in.Name, in.Parent).Scan(&duplicateCode, &duplicateName, &validParent)
		if err != nil {
			return nil, err
		}
		if duplicateCode {
			return httpx.SystemFailure("编码已存在！"), nil
		}
		if duplicateName {
			return httpx.SystemFailure("名称已存在！"), nil
		}
		if !validParent {
			return httpx.SystemFailure("父项不存在"), nil
		}
		result["data"], err = dictionaryItem(tx.QueryRowContext(ctx, `INSERT INTO sys_data_dictionary_t(dic_code,dic_name,dic_parent_code,dic_order_num,
  dic_desc,dic_ext_value1,dic_ext_value2,dic_ext_value3,dic_ext_value4,dic_remark,created_by,last_updated_by)
  VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11) RETURNING `+DictionaryProjection, in.Code, in.Name, in.Parent, in.Order, in.Desc, in.Value1, in.Value2, in.Value3, in.Value4, in.Remark, v.ID))
	case "PUT":
		// The released editor keeps the code, parent and ordering stable.
		if err = tx.QueryRowContext(ctx, "SELECT dic_code FROM sys_data_dictionary_t WHERE dic_id=$1", in.ID).Scan(&target); errors.Is(err, sql.ErrNoRows) {
			return httpx.SystemFailure("编辑对象不存在"), nil
		}
		if err != nil {
			return nil, err
		}
		for _, field := range []*string{in.Value1, in.Value2, in.Value3, in.Value4, in.Desc} {
			if field != nil {
				*field = strings.TrimSpace(*field)
			}
		}
		result["data"], err = dictionaryItem(tx.QueryRowContext(ctx, `UPDATE sys_data_dictionary_t SET dic_name=$2,
  dic_desc=coalesce($3,dic_desc),dic_ext_value1=coalesce($4,dic_ext_value1),dic_ext_value2=coalesce($5,dic_ext_value2),
  dic_ext_value3=coalesce($6,dic_ext_value3),dic_ext_value4=coalesce($7,dic_ext_value4),last_updated_by=$8,last_updated_date=now()
  WHERE dic_id=$1 RETURNING `+DictionaryProjection, in.ID, in.Name, in.Desc, in.Value1, in.Value2, in.Value3, in.Value4, v.ID))
	case "DELETE":
		// Children in all three published editor levels move through this same deletion.
		err = tx.QueryRowContext(ctx, "SELECT dic_code FROM sys_data_dictionary_t WHERE dic_id=$1", in.ID).Scan(&target)
		if errors.Is(err, sql.ErrNoRows) {
			return httpx.SystemFailure("删除对象不存在"), nil
		}
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `WITH RECURSIVE branch(code) AS (
   SELECT dic_code FROM sys_data_dictionary_t WHERE dic_id=$1 UNION SELECT d.dic_code FROM sys_data_dictionary_t d JOIN branch b ON d.dic_parent_code=b.code
  ) DELETE FROM sys_data_dictionary_t d USING branch WHERE d.dic_code=branch.code`, in.ID)
		result["id"] = in.ID
	}
	var dbError *pq.Error
	if errors.As(err, &dbError) && dbError.Code == "23505" {
		return httpx.SystemFailure("编码已存在！"), nil
	}
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO audit_events(project_id,actor,action,target) VALUES($1,$2,$3,$4)", r.PathValue("project"), v.ID, "system.dictionary."+r.Method, target); err != nil {
		return nil, err
	}
	return result, tx.Commit()
}
