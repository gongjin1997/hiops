// Package legacysoftware serves the software-version controller from ops-foundation.
package software

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hiops/internal/store"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const Prefix = store.LegacyURLPrefix + "/foundation/api/software-version"

type Options struct {
	Registry          MicroserviceRegistry
	AllowManualUpload bool
	// DeleteObject removes a repository object when its last reference is
	// deleted. It must enforce the authorized application's repository scope.
	DeleteObject func(context.Context, string, string) error
}

type service struct {
	db *sql.DB
	Options
}

// Register mounts the version and release operation controllers. A platform wrapper sets the trusted
// userid and application headers and performs read and write authorization.
func Register(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, optional ...Options) *Store {
	var opts Options
	if len(optional) > 0 {
		opts = optional[0]
	}
	svc := service{db, opts}
	for path, detail := range map[string]bool{Prefix: false, Prefix + "/detail": true} {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method := r.Method
			if method == http.MethodOptions {
				allow := "GET,HEAD,OPTIONS"
				if !detail {
					allow = "GET,HEAD,POST,PUT,DELETE,OPTIONS"
				}
				w.Header().Set("Allow", allow)
				return
			}
			if method == http.MethodHead {
				method = http.MethodGet
			}
			var result values
			switch {
			case method == http.MethodGet:
				result = svc.query(r, detail)
			case !detail && method == http.MethodPost:
				result = svc.save(r, true)
			case !detail && method == http.MethodPut:
				result = svc.save(r, false)
			case !detail && method == http.MethodDelete:
				result = svc.delete(r)
			default:
				result = advice("系统错误！")
			}
			writeResult(w, r, result)
		})
		if wrap != nil {
			h = wrap(h)
		}
		mux.Handle(path, h)
		mux.Handle(path+"/{$}", h)
	}
	svc.registerRecords(mux, wrap)
	svc.registerArchitecture(mux, wrap)
	svc.registerRepository(mux, wrap)
	return NewStore(db)
}

// IsRead identifies registered GET, HEAD, and OPTIONS methods for the wrapper.
func IsRead(r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	return (path == Prefix || path == Prefix+"/detail" || path == RecordPrefix) && (r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions)
}

type pageInfo struct {
	PageNum           int32 `json:"pageNum"`
	PageSize          int32 `json:"pageSize"`
	Total             int64 `json:"total"`
	Size              int   `json:"size"`
	StartRow          int64 `json:"startRow"`
	EndRow            int64 `json:"endRow"`
	Pages             int   `json:"pages"`
	PrePage           int   `json:"prePage"`
	NextPage          int   `json:"nextPage"`
	IsFirstPage       bool  `json:"isFirstPage"`
	IsLastPage        bool  `json:"isLastPage"`
	HasPreviousPage   bool  `json:"hasPreviousPage"`
	HasNextPage       bool  `json:"hasNextPage"`
	NavigatePages     int   `json:"navigatePages"`
	NavigateFirstPage int   `json:"navigateFirstPage"`
	NavigateLastPage  int   `json:"navigateLastPage"`
}

func (s service) query(r *http.Request, detail bool) values {
	args := parameters(r)
	page, size, err := pageValues(args)
	if err != nil {
		return fail("初始化数据执行异常!" + err.Error())
	}
	where, filter := versionQuery(args)
	var total int64
	if err := s.db.QueryRowContext(r.Context(), `SELECT count(*)`+where, filter...).Scan(&total); err != nil {
		return queryFailure(detail)
	}
	rows := make([]values, 0)
	if total > 0 {
		offset := (min(int64(page), (total-1)/int64(size)+1) - 1) * int64(size)
		rows, err = versionRows(r.Context(), s.db, where, filter, offset, int64(size))
		if err != nil {
			return queryFailure(detail)
		}
	}
	return values{"code": "200", "data": rows, "pageInfo": pageInfo{PageNum: page, PageSize: size, Total: total}}
}

func pageValues(args values) (int32, int32, error) {
	page, size := int32(1), int32(15)
	for _, key := range []string{"pageNum", "pageSize"} {
		raw := stringValue(args[key])
		if raw == "" || raw == "null" || raw == "NULL" {
			continue
		}
		n, err := strconv.ParseInt(strings.ReplaceAll(raw, ",", ""), 10, 32)
		if err != nil {
			return 0, 0, fmt.Errorf("For input string: %q", raw)
		}
		if n > 0 {
			if key == "pageNum" {
				page = int32(n)
			} else {
				size = int32(n)
			}
		}
	}
	return page, size, nil
}

func parameters(r *http.Request) values {
	args := values{}
	query := r.URL.Query()
	if body := query.Get("body"); body != "" {
		dec := json.NewDecoder(strings.NewReader(body))
		dec.UseNumber()
		var nested values
		if dec.Decode(&nested) == nil {
			for k, v := range nested {
				args[k] = v
			}
		}
	}
	for key, vals := range query {
		if len(vals) > 0 {
			args[key] = vals[0]
		}
	}
	return args
}

var plainIdent = regexp.MustCompile(`^[a-zA-Z0-9._-]*$`)
var versionNo = regexp.MustCompile(`^[a-zA-Z0-9.-]*$`)
var tagPattern = regexp.MustCompile(`^[\x{4e00}-\x{9fa5}a-zA-Z0-9._-]*$`)
var filename = regexp.MustCompile(`^[\x{4e00}-\x{9fa5}a-zA-Z0-9._/-]*$`)

type requestConstraint struct {
	prop, blank, lengthErr, patternErr string
	max                                int
	pattern                            *regexp.Regexp
}

var constraints = []requestConstraint{
	{"microService", "微服务名称不能为空", "微服务名称长度不超过64个字符", "微服务名称只能由英文、数字和_-组成", 64, plainIdent},
	{"tag", "标签不能为空", "标签长度不超过64个字符", "标签只能由中文、英文、数字和._-组成", 64, tagPattern},
	{"changeContent", "版本更新内容不能为空", "版本更新内容不能超过256个字符", "", 256, nil},
	{"fileName", "文件名不能为空", "文件名长度不超过64个字符", "文件名只能由中文、英文、数字和._/-组成", 64, filename},
	{"fileUrl", "文件路径不能为空", "文件路径长度不能超过512", "文件路径只能由中文、英文、数字和._/-组成", 512, filename},
	{"versionType", "版本类型不能为空", "版本类型长度不超过64个字符", "版本类型只能由英文、数字和._-组成", 64, plainIdent},
	{"versionNo", "版本号不能为空", "版本号长度不能超过32个字符", "版本号由英文、数字和.-组成", 32, versionNo},
}

func requestObject(r *http.Request) (values, values) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" && !(strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json")) {
		return nil, advice("系统错误！")
	}
	decoder := json.NewDecoder(r.Body)
	decoder.UseNumber()
	var raw values
	if err := decoder.Decode(&raw); err != nil || raw == nil {
		return nil, advice("api请求数据解析失败")
	}
	return raw, nil
}

func bindVersion(r *http.Request) (values, values) {
	raw, problem := requestObject(r)
	if problem != nil {
		return nil, problem
	}
	row := values{}
	for _, field := range versionFields {
		if !deserializedFields[field.property] {
			continue
		}
		v := raw[field.property]
		switch v.(type) {
		case nil:
		case string, json.Number, bool:
			row[field.property] = stringValue(v)
		default:
			return nil, advice("api请求数据解析失败")
		}
	}
	return row, validateRequestFields(row, constraints)
}

func validateRequestFields(row values, rules []requestConstraint) values {
	var messages []string
	for _, field := range rules {
		value := stringValue(row[field.prop])
		if javaBlank(value) {
			messages = append(messages, field.blank)
		}
		if field.max > 0 && len(utf16.Encode([]rune(value))) > field.max {
			messages = append(messages, field.lengthErr)
		}
		if row[field.prop] != nil && field.pattern != nil && !field.pattern.MatchString(value) {
			messages = append(messages, field.patternErr)
		}
	}
	if len(messages) > 0 {
		return advice(strings.Join(messages, ", "))
	}
	return nil
}

func validateEntity(row values, create bool) values {
	var messages []string
	if !create && javaBlank(stringValue(row["id"])) {
		messages = append(messages, "id不能为空")
	}
	for _, field := range []struct{ key, msg string }{
		{"projectId", "项目id不能为空"}, {"projectName", "项目名称不能为空"},
		{"source", "来源不能为空"},
	} {
		if row[field.key] == nil {
			messages = append(messages, field.msg)
		}
	}
	if len(messages) > 0 {
		return fail("对象参数格式不对! " + strings.Join(messages, "||"))
	}
	if strings.EqualFold(strings.TrimSpace(stringValue(row["source"])), store.LegacyExternalArtifactSource) {
		return fail("已移除外部制品库来源，仅支持对象存储、本地存储或手工上传")
	}
	return nil
}

func (s service) save(r *http.Request, create bool) values {
	row, problem := bindVersion(r)
	if problem != nil {
		return problem
	}
	supplement := parameters(r)
	for _, field := range versionFields {
		if row[field.property] != nil || field.property == "createdBy" || field.property == "createdDate" || field.property == "lastUpdatedDate" {
			continue
		}
		if v := supplement[field.property]; v != nil {
			row[field.property] = stringValue(v)
		}
	}
	if problem := validateEntity(row, create); problem != nil {
		return problem
	}
	actor := header(r, "userid")
	now := time.Now().Truncate(time.Millisecond)
	row["lastUpdatedBy"], row["lastUpdatedDate"] = actor, now
	if create {
		row["id"], row["appid"] = uuid(true), appHeader(r)
		row["createdBy"], row["createdDate"] = actor, now
	}
	if err := s.saveRecord(r.Context(), row, create, actor, now); err != nil {
		prefix := "修改软件版本信息失败: "
		if create {
			prefix = "添加软件版本信息失败: "
		}
		return fail(prefix + "数据库操作失败")
	}
	if create {
		row["createdDate"] = now.In(releaseZone).Format(displayDate)
	}
	row["lastUpdatedDate"] = now.In(releaseZone).Format(displayDate)
	for key, value := range row {
		if value == nil {
			delete(row, key)
		}
	}
	return values{"code": "200", "data": row}
}

func (s service) saveRecord(ctx context.Context, row values, create bool, actor any, now time.Time) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	affected, err := writeVersion(ctx, tx, row, create)
	if err != nil {
		return err
	}
	fileURL := stringValue(row["fileUrl"])
	if create || (affected > 0 && fileURL != "") {
		fileID, err := fileByURL(ctx, tx, fileURL)
		if err != nil {
			return err
		}
		if !create {
			if _, err := tx.ExecContext(ctx, `DELETE FROM ops_softversion_package_relations_t WHERE external_id=$1`, row["id"]); err != nil {
				return err
			}
		}
		if fileID != "" {
			_, err := tx.ExecContext(ctx, `INSERT INTO ops_softversion_package_relations_t(id,file_id,external_id,type,created_by,created_date)
 VALUES($1,$2,$3,'foundation',$4,$5)`, uuid(false), fileID, row["id"], actor, now.Format(displayDate))
			if err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s service) delete(r *http.Request) values {
	arg, exists := r.URL.Query()["id"]
	if !exists || len(arg) == 0 {
		return advice("系统错误！")
	}
	id := arg[0]
	inputs := parameters(r)
	// Keep the object URL tied to the same id used for deleting its relation.
	inputs["id"] = id
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		return fail("初始化数据执行异常!数据库操作失败")
	}
	defer tx.Rollback()
	where, args := versionQuery(inputs)
	rows, err := versionRows(ctx, tx, where, args, 0, 1)
	if err != nil {
		return fail("初始化数据执行异常!数据库操作失败")
	}
	if len(rows) == 0 {
		return fail("当前记录不存在！")
	}
	if javaBlank(id) {
		return fail("id不能为空!")
	}
	url := stringValue(rows[0]["fileUrl"])
	count, err := referenceCount(ctx, tx, id)
	if err != nil {
		return fail("数据库操作失败")
	}
	if count == 1 && url != "" {
		app := stringValue(appHeader(r))
		if app != "" && s.DeleteObject == nil {
			return fail("制品仓库删除接口未配置")
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM ops_file_t WHERE file_url=$1`, url); err != nil {
			return fail("数据库操作失败")
		}
		if app != "" {
			if err := s.DeleteObject(ctx, app, url); err != nil {
				return fail(err.Error())
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM ops_softversion_package_relations_t WHERE external_id=$1`, id); err != nil {
		return fail("数据库操作失败")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM ops_soft_version_manager_t WHERE id=$1`, id); err != nil {
		return fail("数据库操作失败")
	}
	if err := tx.Commit(); err != nil {
		return fail("数据库操作失败")
	}
	return values{"code": "200"}
}

func (s service) begin(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(785821901661)`); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}
func queryFailure(detail bool) values {
	if detail {
		return fail("业务执行失败F!数据库操作失败")
	}
	return fail("查询软件版本信息失败: 数据库操作失败")
}
func fail(msg string) values   { return values{"code": "201", "msg": msg} }
func advice(msg string) values { return values{"code": "201", "message": msg} }

func javaBlank(s string) bool {
	return strings.TrimFunc(s, func(c rune) bool { return c <= ' ' }) == ""
}
func stringValue(v any) string {
	switch value := v.(type) {
	case string:
		return value
	case json.Number:
		return value.String()
	case bool:
		return strconv.FormatBool(value)
	case nil:
		return ""
	default:
		return string(jsonBytes(value))
	}
}
func header(r *http.Request, key string) any {
	values := r.Header.Values(key)
	if len(values) == 0 {
		return nil
	}
	return values[0]
}
func appHeader(r *http.Request) any {
	for _, key := range []string{"ops-appid", "X-USER-APPID", "appid"} {
		if value := r.Header.Get(key); value != "" {
			return value
		}
	}
	return header(r, "appid")
}
func writeResult(w http.ResponseWriter, r *http.Request, result values) {
	w.Header().Set("Content-Type", "application/json")
	encoded := jsonBytes(result)
	w.Header().Set("Content-Length", strconv.Itoa(len(encoded)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(encoded)
	}
}

func jsonBytes(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
}
