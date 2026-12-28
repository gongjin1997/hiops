// Package masterdata 管理环境的企业、区域和安全域。
package masterdata

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/httpx"
)

const (
	DefaultPageLimit     = 200
	maxCursorLen         = 2048
	maxQueryRunes        = 200
	maxSourceTypeRunes   = 128
	masterDataCursorKind = "config_master_data"
	masterDataCursorVer  = 1
)

// PageQuery 按环境、应用、操作人和筛选条件限定游标。
type PageQuery struct {
	EnvID    string
	AppID    string
	Subject  string
	RawQuery string
}

type MasterDataWriteRequest struct {
	SourceName  string `json:"sourceName" label:"基础数据名称" required:"true" minLength:"1" pattern:"\\S"`
	SourceType  string `json:"sourceType" label:"基础数据类型" required:"true" minLength:"1" pattern:"\\S" enum:"enterprise,region,security_domain"`
	ParentID    string `json:"parentId" label:"上级节点编号"`
	Code        string `json:"code" label:"编码"`
	Description string `json:"description" label:"说明"`
}

type MasterDataWriteResponse struct {
	MasterDataWriteRequest
	ID         string    `json:"id" label:"节点编号"`
	AppID      string    `json:"appId" label:"应用编号"`
	UpdatedBy  string    `json:"updatedBy" label:"更新人编号"`
	CreateDate time.Time `json:"createDate" label:"创建时间"`
}

type MasterDataItem struct {
	MasterDataWriteResponse
	ChildCount     int `json:"childCount" label:"下级节点数"`
	HostCount      int `json:"hostCount" label:"主机数"`
	RuleCount      int `json:"ruleCount" label:"区域规则数"`
	ReferenceCount int `json:"referenceCount" label:"主机和规则引用总数"`
}

type MasterDataPage struct {
	Items      []MasterDataItem `json:"items" required:"true" label:"基础数据节点"`
	Total      int              `json:"total" required:"true" label:"总条数"`
	NextCursor string           `json:"nextCursor,omitempty" label:"下一页游标"`
}

type pageCursor struct {
	Version    int    `json:"v"`
	Kind       string `json:"kind"`
	EnvID      string `json:"env"`
	AppID      string `json:"app"`
	Subject    string `json:"sub"`
	SourceType string `json:"sourceType,omitempty"`
	Query      string `json:"q,omitempty"`
	Sequence   *int64 `json:"seq"`
	ID         string `json:"id"`
}

func cursorSubject(actor httpx.Actor) string {
	return strings.TrimSpace(actor.SubjectType) + ":" + strings.TrimSpace(actor.ID)
}

func isValidPGText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func decodeCursor(raw string, wantEnv, wantApp, wantSub, wantSourceType, wantQ string) (pageCursor, bool) {
	if !isValidPGText(raw) {
		return pageCursor{}, false
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxCursorLen {
		return pageCursor{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(data) == 0 {
		return pageCursor{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cur pageCursor
	if err := dec.Decode(&cur); err != nil {
		return pageCursor{}, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return pageCursor{}, false
	}
	if cur.Version != masterDataCursorVer ||
		cur.Kind != masterDataCursorKind ||
		cur.EnvID != wantEnv ||
		cur.AppID != wantApp ||
		cur.Subject != wantSub ||
		cur.SourceType != wantSourceType ||
		cur.Query != wantQ ||
		cur.Sequence == nil ||
		*cur.Sequence < 0 ||
		strings.TrimSpace(cur.ID) == "" ||
		!isValidPGText(cur.ID) ||
		!isValidPGText(cur.EnvID) ||
		!isValidPGText(cur.AppID) ||
		!isValidPGText(cur.Subject) ||
		!isValidPGText(cur.SourceType) ||
		!isValidPGText(cur.Query) {
		return pageCursor{}, false
	}
	return cur, true
}

// QueryPage 按环境和调用人校验筛选条件，再在同一快照中读取页和引用计数。
func QueryPage(ctx context.Context, db *sql.DB, req PageQuery) (MasterDataPage, error) {
	var fe httpx.FieldErrors
	checked := func(key, value string) string {
		if !isValidPGText(value) {
			fe.Add(key, "标识包含无效字符")
		}
		return strings.TrimSpace(value)
	}
	req.EnvID = checked("envId", req.EnvID)
	req.AppID = checked("appId", req.AppID)
	req.Subject = checked("subject", req.Subject)

	// URL.Query 会静默丢弃转义错误的值，不能把无效筛选当成无限制查询。
	values := make(map[string]string, 4)
	for part := range strings.SplitSeq(req.RawQuery, "&") {
		k, v, _ := strings.Cut(part, "=")
		key, err := url.QueryUnescape(k)
		if err != nil {
			continue
		}
		switch key {
		case "sourceType", "q", "limit", "cursor":
		default:
			continue
		}
		if _, seen := values[key]; seen {
			fe.Add(key, "参数不能重复")
			values[key] = ""
			continue
		}
		value, err := url.QueryUnescape(v)
		if err != nil || !isValidPGText(value) {
			fe.Add(key, "参数包含无效字符")
			value = ""
		}
		values[key] = strings.TrimSpace(value)
	}
	sourceType, query := values["sourceType"], values["q"]
	if utf8.RuneCountInString(sourceType) > maxSourceTypeRunes {
		fe.Add("sourceType", "基础数据类型长度无效")
	}
	if utf8.RuneCountInString(query) > maxQueryRunes {
		fe.Add("q", "查询关键词不能超过 200 字")
	}
	limit := DefaultPageLimit
	if raw := values["limit"]; raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > httpx.MaxPageSize {
			fe.Add("limit", "单页条数须为 1 至 "+strconv.Itoa(httpx.MaxPageSize)+" 的整数")
		}
		limit = v
	}
	var cur pageCursor
	if raw := values["cursor"]; raw != "" {
		var ok bool
		cur, ok = decodeCursor(raw, req.EnvID, req.AppID, req.Subject, sourceType, query)
		if !ok {
			fe.Add("cursor", "分页游标无效或已与当前环境、身份或筛选条件不匹配")
		}
	}
	if fe.Any() {
		return MasterDataPage{}, &fe
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MasterDataPage{}, err
	}
	defer tx.Rollback()

	const filter = ` FROM config_master_data
 WHERE app_id IN ($1,'cmdb_system') AND ($2='' OR source_type=$2)
 AND ($3='' OR strpos(lower(id),$3)>0 OR strpos(lower(source_name),$3)>0
 OR strpos(lower(code),$3)>0 OR strpos(lower(description),$3)>0)`
	q := strings.ToLower(query)
	page := MasterDataPage{Items: make([]MasterDataItem, 0, limit)}
	if err := tx.QueryRowContext(ctx, `SELECT count(*)`+filter, req.AppID, sourceType, q).Scan(&page.Total); err != nil {
		return MasterDataPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,app_id,source_name,source_type,COALESCE(parent_id,''),code,description,updated_by,created_at,sequence`+filter+
		` AND ($4::bigint IS NULL OR (sequence,id)>($4,$5)) ORDER BY sequence,id LIMIT $6`, req.AppID, sourceType, q, cur.Sequence, cur.ID, limit+1)
	if err != nil {
		return MasterDataPage{}, err
	}
	defer rows.Close()
	var seq int64

	for rows.Next() {
		if len(page.Items) == limit {
			page.NextCursor = httpx.EncodeCursor(pageCursor{Version: masterDataCursorVer, Kind: masterDataCursorKind, EnvID: req.EnvID, AppID: req.AppID,
				Subject: req.Subject, SourceType: sourceType, Query: query, Sequence: &seq, ID: page.Items[len(page.Items)-1].ID})
			break
		}
		var n MasterDataItem
		if err := rows.Scan(&n.ID, &n.AppID, &n.SourceName, &n.SourceType, &n.ParentID, &n.Code, &n.Description, &n.UpdatedBy, &n.CreateDate, &seq); err != nil {
			return MasterDataPage{}, err
		}
		page.Items = append(page.Items, n)

	}
	if err := rows.Close(); err != nil {
		return MasterDataPage{}, err
	}
	if err := rows.Err(); err != nil {
		return MasterDataPage{}, err
	}
	if err := countReferences(ctx, tx, req.EnvID, req.AppID, page.Items); err != nil {
		return MasterDataPage{}, err
	}
	return page, tx.Commit()
}

// ServePaged 读取当前应用及内置分组，分页、总数和引用数共用同一个快照。
func ServePaged(
	w http.ResponseWriter,
	r *http.Request,
	projectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool),
	openEnvDB func(context.Context, string) (*sql.DB, string, error),
) {
	actor, ok := projectAuth(w, r, "viewer")
	if !ok {
		return
	}
	envID := strings.TrimSpace(r.PathValue("environment"))
	envDB, appID, err := openEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	resp, err := QueryPage(r.Context(), envDB, PageQuery{
		EnvID: envID, AppID: appID, Subject: cursorSubject(actor), RawQuery: r.URL.RawQuery,
	})
	if err != nil {
		if fieldErrs, isField := httpx.AsFieldErrors(err); isField {
			httpx.FailFields(w, fieldErrs.List())
			return
		}
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}
