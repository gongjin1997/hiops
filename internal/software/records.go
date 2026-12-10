package software

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hiops/internal/store"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

const RecordPrefix = store.LegacyURLPrefix + "/foundation/api/softVersionOperaRecord"

// RecordSchema is the migration for the operational release history mapper.
const RecordSchema = `
CREATE TABLE ops_softversion_release_operarecord_t (
 id varchar(50) PRIMARY KEY,
 app_name text,
 appid text,
 micro_version_id text,
 micro_service text,
 file_name text,
 change_content text,
 version_type text,
 version_no text,
 four_type text,
 four_number text,
 change_app text,
 tag text,
 implementor text,
 release_time text,
 release_status integer,
 status_update_time timestamptz(6),
 name_cn text,
 prod_name_cn text,
 sub_prod_name_cn text,
 file_url text
);
CREATE INDEX legacy_software_record_updated ON ops_softversion_release_operarecord_t(status_update_time DESC);
CREATE INDEX legacy_software_record_microversion ON ops_softversion_release_operarecord_t(micro_version_id);
`

var recordFields = []mappedField{
	{"id", "id"}, {"appName", "app_name"}, {"appid", "appid"}, {"microVersionId", "micro_version_id"},
	{"microService", "micro_service"}, {"fileName", "file_name"}, {"changeContent", "change_content"},
	{"versionType", "version_type"}, {"versionNo", "version_no"}, {"fourType", "four_type"},
	{"fourNumber", "four_number"}, {"changeApp", "change_app"}, {"tag", "tag"}, {"implementor", "implementor"},
	{"releaseTime", "release_time"}, {"releaseStatus", "release_status"}, {"statusUpdateTime", "status_update_time"},
	{"nameCn", "name_cn"}, {"prodNameCn", "prod_name_cn"}, {"subProdNameCn", "sub_prod_name_cn"}, {"fileUrl", "file_url"},
}

var implementorPattern = regexp.MustCompile(`^[A-Za-z]{0,3}[0-9]{6,8}$`)

var recordConstraints = []requestConstraint{
	{"changeContent", "变更内容不能为空", "变更内容不能超过256个字符", "", 256, nil},
	{"fourNumber", "关联单号不能为空", "关联单号长度不能超过64个字符", "关联单号只能由英文、数字和._-组成", 64, plainIdent},
	{"changeApp", "变更平台不能为空", "变更平台长度不超过64个字符", "变更平台只能由英文、数字和._-组成", 64, plainIdent},
	{"implementor", "实施人不能为空", "实施人长度不超过64个字符", "实施人只能由英文、数字和_-组成", 64, implementorPattern},
	{"releaseTime", "发布时间不能为空", "", "", 0, nil},
}

func (s service) registerRecords(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var result values
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			result = s.queryRecords(r)
		case http.MethodPost:
			result = s.saveRecordOperation(r, true)
		case http.MethodPut:
			result = s.saveRecordOperation(r, false)
		case http.MethodDelete:
			result = s.deleteRecordOperation(r)
		case http.MethodOptions:
			w.Header().Set("Allow", "GET,HEAD,POST,PUT,DELETE,OPTIONS")
			return
		default:
			result = advice("系统错误！")
		}
		writeResult(w, r, result)
	})
	if wrap != nil {
		handler = wrap(handler)
	}
	mux.Handle(RecordPrefix, handler)
	mux.Handle(RecordPrefix+"/{$}", handler)
}

func (s service) saveRecordOperation(r *http.Request, create bool) values {
	body, problem := requestObject(r)
	if problem != nil {
		return problem
	}
	row := values{}
	for _, field := range recordFields {
		value := body[field.property]
		if value == nil {
			continue
		}
		switch field.property {
		case "releaseStatus":
			converted, valid := recordStatus(value)
			if !valid {
				return advice("api请求数据解析失败")
			}
			if converted != nil {
				row[field.property] = *converted
			}
		case "statusUpdateTime":
			if !validJSONDate(value) {
				return advice("api请求数据解析失败")
			}
		default:
			switch value.(type) {
			case string, json.Number, bool:
				row[field.property] = stringValue(value)
			default:
				return advice("api请求数据解析失败")
			}
		}
	}
	if problem := validateRequestFields(row, recordConstraints); problem != nil {
		return problem
	}
	extra := parameters(r)
	for _, field := range recordFields {
		if row[field.property] != nil || field.property == "statusUpdateTime" || extra[field.property] == nil {
			continue
		}
		value := extra[field.property]
		if field.property == "releaseStatus" {
			converted, valid := recordStatus(value)
			if !valid {
				if create {
					return fail("添加软件版本发布操作记录失败!")
				}
				return fail("修改软件版本发布操作记录失败!")
			}
			if converted != nil {
				row[field.property] = *converted
			}
		} else {
			row[field.property] = stringValue(value)
		}
	}
	if create {
		row["id"] = uuid(true)
	}
	now := time.Now().Truncate(time.Millisecond)
	row["statusUpdateTime"] = now
	if err := persistRecord(r.Context(), s.db, row, create); err != nil {
		if create {
			return fail("添加软件版本发布操作记录失败!")
		}
		return fail("修改软件版本发布操作记录失败!")
	}
	if project := r.PathValue("project"); project != "" {
		action := "software.release.update"
		if create {
			action = "software.release.create"
		}
		target := stringValue(row["id"])
		if svc := stringValue(row["microService"]); svc != "" {
			target = svc
			if ver := stringValue(row["versionNo"]); ver != "" {
				target += ":" + ver
			}
		}
		actor := r.Header.Get("userid")
		if actor == "" {
			actor = stringValue(row["implementor"])
		}
		_ = recordSoftwareAudit(r.Context(), s.db, project, actor, action, "software.release", target, "software_record:"+stringValue(row["id"]), map[string]any{
			"recordId":      stringValue(row["id"]),
			"service":       stringValue(row["microService"]),
			"version":       stringValue(row["versionNo"]),
			"changeContent": stringValue(row["changeContent"]),
		})
	}
	row["statusUpdateTime"] = now.In(releaseZone).Format(displayDate)
	return values{"code": "200", "data": row}
}

func recordStatus(value any) (*int32, bool) {
	raw := strings.TrimSpace(stringValue(value))
	if raw == "" || raw == "null" {
		return nil, true
	}
	if n, err := strconv.ParseInt(raw, 10, 32); err == nil {
		return new(int32(n)), true
	}
	if _, isString := value.(string); !isString {
		if n, err := strconv.ParseFloat(raw, 64); err == nil && n >= -2147483648 && n <= 2147483647 {
			return new(int32(n)), true
		}
	}
	return nil, false
}

func validJSONDate(value any) bool {
	if str, ok := value.(string); ok {
		if str == "" || str == "null" {
			return true
		}
		if _, err := strconv.ParseInt(str, 10, 64); err == nil {
			return true
		}
		for _, layout := range []string{displayDate, "2006-01-02", time.RFC3339Nano, time.RFC1123Z} {
			if _, err := time.Parse(layout, str); err == nil {
				return true
			}
		}
		return false
	}
	_, err := strconv.ParseInt(stringValue(value), 10, 64)
	return err == nil
}

func hasLegacyRecordTable(ctx context.Context, db dbRunner) bool {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('ops_softversion_release_operarecord_t') IS NOT NULL`).Scan(&exists); err != nil {
		return false
	}
	return exists
}

func persistRecord(ctx context.Context, db dbRunner, row values, create bool) error {
	if !hasLegacyRecordTable(ctx, db) {
		// ops_softversion_release_operarecord_t was merged into audit_env_events and dropped in P4-12.
		return nil
	}
	var columns, bind []string
	var args []any
	for _, field := range recordFields {
		value := row[field.property]
		if !create && (value == nil || value == "") {
			continue
		}
		columns = append(columns, field.column)
		args = append(args, value)
		bind = append(bind, fmt.Sprintf("$%d", len(args)))
	}
	if create {
		_, err := db.ExecContext(ctx, "INSERT INTO ops_softversion_release_operarecord_t("+strings.Join(columns, ",")+
			") VALUES("+strings.Join(bind, ",")+")", args...)
		return err
	}
	for i, column := range columns {
		columns[i] = column + "=" + bind[i]
	}
	args = append(args, row["id"])
	_, err := db.ExecContext(ctx, "UPDATE ops_softversion_release_operarecord_t SET "+strings.Join(columns, ",")+
		fmt.Sprintf(" WHERE id=$%d", len(args)), args...)
	return err
}

func (s service) deleteRecordOperation(r *http.Request) values {
	ids, exists := r.URL.Query()["id"]
	if !exists || len(ids) == 0 {
		return advice("系统错误！")
	}
	id := strings.Join(ids, ",")
	if hasLegacyRecordTable(r.Context(), s.db) {
		if _, err := s.db.ExecContext(r.Context(), `DELETE FROM ops_softversion_release_operarecord_t WHERE id=$1`, id); err != nil {
			return fail("删除软件版本发布记录失败!")
		}
	}
	if project := r.PathValue("project"); project != "" {
		_ = recordSoftwareAudit(r.Context(), s.db, project, r.Header.Get("userid"), "software.release.delete", "software.release", id, "", nil)
	}
	return values{"code": "200"}
}

// These are the six fields in the released Java String-keyed HashMap's
// iteration order. PageHelper consumes pagination on that first mapper call.
var recordUnionOrder = []string{"subProdNameCn", "appName", "appid", "nameCn", "prodNameCn", "microService"}

func (s service) queryRecords(r *http.Request) values {
	filter := parameters(r)
	number, size, err := pageValues(filter)
	if err != nil {
		return fail("初始化数据执行异常!" + err.Error())
	}
	if !hasLegacyRecordTable(r.Context(), s.db) {
		return values{"code": "200", "data": []releaseRecord{}, "pageInfo": values{"pageNum": number, "pageSize": size, "total": 0}}
	}
	unions := make(map[string][]string)
	for _, key := range recordUnionOrder {
		value := stringValue(filter[key])
		if value == "" {
			continue
		}
		terms := strings.Split(value, ",")
		for len(terms) > 0 && terms[len(terms)-1] == "" {
			terms = terms[:len(terms)-1]
		}
		unions[key] = terms
		delete(filter, key)
	}
	resultItems := make([]releaseRecord, 0)
	if len(unions) == 0 {
		list, problem := s.readRecords(r.Context(), filter, number, size)
		if problem != nil {
			return problem
		}
		resultItems = list
	} else {
		pageEnabled := true
		for _, key := range recordUnionOrder {
			terms, exists := unions[key]
			if !exists {
				continue
			}
			filter[key] = terms
			branchPage, branchSize := int32(0), int32(0)
			if pageEnabled {
				branchPage, branchSize = number, size
				pageEnabled = false
			}
			list, problem := s.readRecords(r.Context(), filter, branchPage, branchSize)
			delete(filter, key)
			if problem != nil {
				return problem
			}
			resultItems = append(resultItems, list...)
		}
	}
	start, end := stringValue(filter["startTime"]), stringValue(filter["endTime"])
	assigned := make(map[string]bool, len(resultItems))
	filtered := make([]releaseRecord, 0, len(resultItems))
	for _, item := range resultItems {
		if start != "" && end != "" {
			matches, problem := recordOverlaps(item.row["releaseTime"], start, end)
			if problem != nil {
				return problem
			}
			if !matches {
				continue
			}
		}
		id := stringValue(item.row["id"])
		if assigned[id] {
			continue
		}
		assigned[id] = true
		filtered = append(filtered, item)
	}
	if len(filtered) > 1 {
		for _, item := range filtered {
			if item.updated == nil {
				return recordFailure("null")
			}
		}
		sort.SliceStable(filtered, func(i, j int) bool { return filtered[i].updated.After(*filtered[j].updated) })
	}
	out := make([]values, 0, len(filtered))
	for _, item := range filtered {
		out = append(out, item.row)
	}
	return values{"code": "200", "data": out, "pageInfo": pageInfo{PageNum: number, PageSize: size, Total: int64(len(out))}}
}

func recordFailure(detail string) values { return fail("业务执行失败F!" + detail) }

type releaseRecord struct {
	row     values
	updated *time.Time
}

func (s service) readRecords(ctx context.Context, filter values, page, size int32) ([]releaseRecord, values) {
	where, args, problem := recordWhere(filter)
	if problem != nil {
		return nil, problem
	}
	selectColumns := make([]string, 0, len(recordFields))
	for _, field := range recordFields {
		selectColumns = append(selectColumns, field.column)
	}
	q := `SELECT ` + strings.Join(selectColumns, ",") + where + ` ORDER BY status_update_time DESC`
	if size > 0 {
		var total int64
		if err := s.db.QueryRowContext(ctx, "SELECT count(*)"+where, args...).Scan(&total); err != nil {
			return nil, recordFailure("查询软件版本发布操作记录失败")
		}
		if total == 0 {
			return []releaseRecord{}, nil
		}
		offset := (min(int64(page), (total-1)/int64(size)+1) - 1) * int64(size)
		args = append(args, size, offset)
		q += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, recordFailure("查询软件版本发布操作记录失败")
	}
	defer rows.Close()
	list := make([]releaseRecord, 0)
	for rows.Next() {
		record, err := decodeRecord(rows)
		if err != nil {
			return nil, recordFailure("查询软件版本发布操作记录失败")
		}
		list = append(list, record)
	}
	if rows.Err() != nil {
		return nil, recordFailure("查询软件版本发布操作记录失败")
	}
	return list, nil
}

func recordWhere(filter values) (string, []any, values) {
	var args []any
	var sql strings.Builder
	sql.WriteString(" FROM ops_softversion_release_operarecord_t WHERE true")
	for _, field := range recordFields {
		input := filter[field.property]
		if input == nil {
			continue
		}
		switch field.property {
		case "appName", "appid", "nameCn", "prodNameCn", "subProdNameCn", "microService":
			var terms []string
			switch v := input.(type) {
			case []string:
				for _, item := range v {
					if item != "" {
						terms = append(terms, item)
					}
				}
			default:
				if value := stringValue(v); value != "" {
					terms = []string{value}
				}
			}
			if len(terms) == 0 {
				continue
			}
			args = append(args, pq.Array(terms))
			fmt.Fprintf(&sql, " AND %s = ANY($%d)", field.column, len(args))
		case "releaseStatus":
			converted, valid := recordStatus(input)
			if !valid {
				return "", nil, recordFailure("发布状态参数格式错误")
			}
			if converted == nil {
				continue
			}
			args = append(args, *converted)
			fmt.Fprintf(&sql, " AND %s = $%d", field.column, len(args))
		default:
			value := stringValue(input)
			if value == "" {
				continue
			}
			args = append(args, value)
			fmt.Fprintf(&sql, " AND %s = $%d", field.column, len(args))
			if field.property == "statusUpdateTime" {
				sql.WriteString("::timestamptz")
			}
		}
	}
	return sql.String(), args, nil
}

func decodeRecord(rows *sql.Rows) (releaseRecord, error) {
	text := make([]*string, len(recordFields))
	args := make([]any, len(recordFields))
	var status *int32
	var updated *time.Time
	for i, field := range recordFields {
		switch field.property {
		case "releaseStatus":
			args[i] = &status
		case "statusUpdateTime":
			args[i] = &updated
		default:
			args[i] = &text[i]
		}
	}
	if err := rows.Scan(args...); err != nil {
		return releaseRecord{}, err
	}
	result := values{}
	for i, field := range recordFields {
		if text[i] != nil {
			result[field.property] = *text[i]
		}
	}
	if status != nil {
		result["releaseStatus"] = *status
	}
	if updated != nil {
		result["statusUpdateTime"] = updated.In(releaseZone).Format(displayDate)
	}
	return releaseRecord{row: result, updated: updated}, nil
}

func recordOverlaps(interval any, inputStart, inputEnd string) (bool, values) {
	if interval == nil {
		return false, recordFailure("null")
	}
	parts := strings.Split(stringValue(interval), "~")
	for len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) < 2 {
		return false, recordFailure(strconv.Itoa(len(parts)))
	}
	from, okFrom := parseReleaseIntervalDate(parts[0])
	through, okThrough := parseReleaseIntervalDate(parts[1])
	start, okStart := parseReleaseIntervalDate(inputStart)
	end, okEnd := parseReleaseIntervalDate(inputEnd)
	if !okFrom || !okThrough || !okStart || !okEnd {
		return false, recordFailure("null")
	}
	return !from.Before(start) && !from.After(end) || !through.Before(start) && !through.After(end) || !from.After(start) && !through.Before(end), nil
}

var intervalDate = regexp.MustCompile(`^\s*([+-]?\d+)-([+-]?\d+)-([+-]?\d+) (\d+):(\d+):(\d+)`)

func parseReleaseIntervalDate(value string) (time.Time, bool) {
	match := intervalDate.FindStringSubmatch(value)
	if match == nil {
		return time.Time{}, false
	}
	parts := [6]int{}
	for i, arg := range match[1:] {
		n, err := strconv.ParseInt(arg, 10, 32)
		if err != nil {
			return time.Time{}, false
		}
		parts[i] = int(n)
	}
	return time.Date(parts[0], time.Month(parts[1]), parts[2], parts[3], parts[4], parts[5], 0, time.Local), true
}
