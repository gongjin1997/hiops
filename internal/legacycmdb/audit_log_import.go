package legacycmdb

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ImportAuditLog reads newline-delimited cmdb_log documents or Elasticsearch
// search hits. The caller supplies a transaction in the selected environment
// and the exact original and destination application IDs. The caller controls
// the final commit. A failed batch leaves no imported rows in the transaction.
func ImportAuditLog(ctx context.Context, tx *sql.Tx, input io.Reader, sourceApp, targetApp string) (inserted, unchanged int, err error) {
	if tx == nil || input == nil || !validImportedAuditID(sourceApp) || !validImportedAuditID(targetApp) {
		return 0, 0, errors.New("CMDB 日志导入需要环境事务、输入和有效的源及目标应用标识")
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT liveops_cmdb_log_import"); err != nil {
		return 0, 0, auditImportDBError("无法建立 CMDB 日志导入保存点", err)
	}
	defer func() {
		if err == nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, e := tx.ExecContext(cleanup, "ROLLBACK TO SAVEPOINT liveops_cmdb_log_import"); e != nil {
			err = errors.Join(err, errors.New("无法回滚 CMDB 日志导入，必须回滚环境事务"))
			return
		}
		if _, e := tx.ExecContext(cleanup, "RELEASE SAVEPOINT liveops_cmdb_log_import"); e != nil {
			err = errors.Join(err, errors.New("无法释放 CMDB 日志导入保存点，必须回滚环境事务"))
		}
	}()

	// Imports into this physical table all share the primary-key namespace,
	// even for different apps. Serialize their row acquisition order.
	var tableOID string
	err = tx.QueryRowContext(ctx, `SELECT c.oid::text FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE c.oid=to_regclass('legacy_cmdb_documents') AND n.nspname=current_schema()`).Scan(&tableOID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, errors.New("当前环境没有独立的 CMDB 日志目标表")
	}
	if err != nil {
		return 0, 0, auditImportDBError("无法确定 CMDB 日志目标表", err)
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "cmdb-log-import:"+tableOID); err != nil {
		return 0, 0, auditImportDBError("无法锁定 CMDB 日志目标表", err)
	}
	add, err := tx.PrepareContext(ctx, `INSERT INTO legacy_cmdb_documents(kind,id,payload)
 VALUES($1,$2,$3::jsonb) ON CONFLICT(kind,id) DO NOTHING`)
	if err != nil {
		return 0, 0, auditImportDBError("无法准备 CMDB 日志写入", err)
	}
	defer add.Close()
	same, err := tx.PrepareContext(ctx, `SELECT payload=$3::jsonb
 FROM legacy_cmdb_documents WHERE kind=$1 AND id=$2 FOR SHARE`)
	if err != nil {
		return 0, 0, auditImportDBError("无法准备 CMDB 日志核对", err)
	}
	defer same.Close()

	scanner := bufio.NewScanner(input)
	// Read one exported record at a time. Its discarded response body can be
	// much larger than the audit fields retained by the platform.
	scanner.Buffer(make([]byte, 64<<10), math.MaxInt)
	line := 0
	for scanner.Scan() {
		line++
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		raw := scanner.Bytes()
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		entry, err := parseAuditImport(raw, sourceApp, targetApp)
		if err != nil {
			return 0, 0, fmt.Errorf("CMDB 日志第 %d 行 %w", line, err)
		}
		serialized, err := json.Marshal(entry)
		if err != nil {
			return 0, 0, fmt.Errorf("CMDB 日志第 %d 行无法序列化", line)
		}
		res, err := add.ExecContext(ctx, cmdbAuditCatalog, entry.str("id"), string(serialized))
		if err != nil {
			return 0, 0, auditImportDBError(fmt.Sprintf("CMDB 日志第 %d 行写入失败", line), err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, 0, auditImportDBError(fmt.Sprintf("CMDB 日志第 %d 行写入结果未知", line), err)
		}
		if n == 1 {
			inserted++
			continue
		}
		var equal bool
		err = same.QueryRowContext(ctx, cmdbAuditCatalog, entry.str("id"), string(serialized)).Scan(&equal)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, 0, auditImportDBError(fmt.Sprintf("CMDB 日志第 %d 行无法核对原主键", line), err)
		}
		if !equal {
			return 0, 0, fmt.Errorf("CMDB 日志第 %d 行主键冲突或记录已变更", line)
		}
		unchanged++
	}
	if scanner.Err() != nil {
		return 0, 0, fmt.Errorf("CMDB 日志第 %d 行读取失败", line+1)
	}
	if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT liveops_cmdb_log_import"); err != nil {
		return 0, 0, auditImportDBError("无法完成 CMDB 日志导入", err)
	}
	return inserted, unchanged, nil
}

func auditImportDBError(message string, err error) error {
	// PostgreSQL error details can include user data. Retain SQLSTATE for
	// callers to identify retryable failures without exposing source values.
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return fmt.Errorf("%s (SQLSTATE %s)", message, state.SQLState())
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errors.New(message)
}

func readAuditImportObject(raw []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("含无效 UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		return nil, errors.New("必须是 JSON 对象")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, errors.New("JSON 语法无效")
		}
		name := key.(string)
		if _, exists := fields[name]; exists {
			return nil, errors.New("存在重复 JSON 字段")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, errors.New("JSON 语法无效")
		}
		fields[name] = value
	}
	if _, err := dec.Token(); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return nil, errors.New("JSON 语法无效")
	}
	return fields, nil
}

func parseAuditImport(raw []byte, sourceApp, targetApp string) (doc, error) {
	row, err := readAuditImportObject(raw)
	if err != nil {
		return nil, err
	}
	index, err := auditImportValue(row["_index"], false)
	if err != nil || index != "" && index != cmdbAuditCatalog {
		return nil, errors.New("Elasticsearch 导出不是 cmdb_log 索引")
	}
	var hitID string
	if source, wrapped := row["_source"]; wrapped {
		hitID, err = auditImportValue(row["_id"], false)
		if err != nil || !validImportedAuditID(hitID) {
			return nil, errors.New("Elasticsearch 导出缺少有效 _id")
		}
		row, err = readAuditImportObject(source)
		if err != nil {
			return nil, err
		}
	}
	id, err := auditImportValue(row["id"], false)
	if err != nil {
		return nil, errors.New("原日志 id 无效")
	}
	if id == "" {
		id = hitID
	}
	if !validImportedAuditID(id) {
		return nil, errors.New("原日志缺少有效 id")
	}
	if hitID != "" && id != hitID {
		return nil, errors.New("原日志 id 与 _id 冲突")
	}
	app, err := auditImportField(row, false, "opsAppid", "ops_appid")
	if err != nil || app != sourceApp {
		return nil, errors.New("原日志的所属应用与所选源应用不符")
	}

	entry := doc{"id": id, "opsAppid": targetApp}
	for _, field := range auditImportFields {
		value, err := auditImportField(row, field.numeric, field.name, field.alias)
		if err != nil {
			return nil, fmt.Errorf("字段 %s 的格式或别名不一致", field.name)
		}
		if value == "" {
			continue
		}
		if field.name == "message" {
			status := 0
			if entry.str("status") == "success" || entry.str("status") == "200" {
				status = http.StatusOK
			}
			entry["message"] = safeAuditMessage(result{Status: status, Message: value})
			continue
		}
		if err := putAuditImportField(entry, field.name, value); err != nil {
			return nil, err
		}
	}
	return entry, nil
}

type auditImportFieldSpec struct {
	name, alias string
	numeric     bool
}

var auditImportFields = []auditImportFieldSpec{
	{"operation", "", false}, {"operationType", "operation_type", false},
	{"status", "", true}, {"resultStatus", "result_status", true}, {"message", "", false},
	{"userAppid", "X_USER_APPID", false}, {"w3Account", "w3_account", false},
	{"className", "class_name", false}, {"methodName", "method_name", false},
	{"businessId", "business_id", false}, {"businessDesc", "business_desc", false}, {"logId", "log_id", false},
	{"createdBy", "created_by", false}, {"createdDate", "created_date", false},
	{"lastUpdatedBy", "last_updated_by", false}, {"lastUpdatedDate", "last_updated_date", false},
	{"timestamp", "", true}, {"resourcePath", "resource_path", false},
}

func auditImportField(row map[string]json.RawMessage, numeric bool, name, alias string) (string, error) {
	value, err := auditImportValue(row[name], numeric)
	if err != nil || alias == "" {
		return value, err
	}
	alternate, err := auditImportValue(row[alias], numeric)
	if err != nil || value != "" && alternate != "" && value != alternate {
		return "", errors.New("无法核对别名")
	}
	if value == "" {
		value = alternate
	}
	return value, nil
}

func auditImportValue(raw json.RawMessage, numeric bool) (string, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", nil
	}
	if numeric && raw[0] != '"' {
		if _, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
			return string(raw), nil
		}
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", errors.New("不是受支持的标量")
	}
	return value, nil
}

func validImportedAuditID(value string) bool {
	if value == "" || len(value) > 512 || !utf8.ValidString(value) {
		return false
	}
	for _, char := range value {
		if !unicode.IsLetter(char) && !unicode.IsNumber(char) && !strings.ContainsRune("_.:@-+", char) {
			return false
		}
	}
	return true
}

func putAuditImportField(entry doc, name, value string) error {
	switch name {
	case "businessDesc":
		// LogAspect gets descriptions exclusively from ServiceDescription.
		if !safeAuditImportDescription(value) {
			return nil
		}
	case "operation":
		switch value {
		case "创建", "修改", "删除", "查询":
		default:
			if !validImportedAuditPath(value) {
				return errors.New("原操作标签或路径无效")
			}
		}
	case "resourcePath":
		if !validImportedAuditPath(value) {
			return errors.New("原日志路径未登记")
		}
	case "operationType":
		if _, valid := auditOperations[value]; !valid && value != http.MethodGet {
			return errors.New("原日志操作类型无效")
		}
	case "status", "resultStatus":
		if number, err := strconv.ParseInt(value, 10, 32); err == nil {
			value = strconv.FormatInt(number, 10)
			if name == "resultStatus" {
				entry[name] = number
				return nil
			}
		} else if name == "resultStatus" || value != "success" && value != "fail" {
			return errors.New("原日志状态无效")
		}
	case "timestamp":
		if _, err := strconv.ParseInt(value, 10, 64); err == nil {
			break
		}
		fallthrough
	case "createdDate", "lastUpdatedDate":
		if _, err := time.Parse(auditDateFormat, value); err != nil {
			return fmt.Errorf("原日志字段 %s 日期无效", name)
		}
	default:
		if !validImportedAuditID(value) {
			return fmt.Errorf("原日志字段 %s 的标识无效", name)
		}
	}
	entry[name] = value
	return nil
}

func safeAuditImportDescription(value string) bool {
	for _, route := range cmdbLogRoutes {
		if route.description == value {
			return true
		}
	}
	return false
}

func validImportedAuditPath(value string) bool {
	suffix, found := strings.CutPrefix(value, Prefix)
	if !found {
		return false
	}
	for verb := range auditOperations {
		if _, ok := cmdbLogRoutes[verb+" "+suffix]; ok {
			return true
		}
	}
	// Older Go audit records store the actual dynamic menu model in the path.
	for _, action := range []string{"/dynamicmenu/save/", "/dynamicmenu/put/", "/dynamicmenu/del/"} {
		if model, ok := strings.CutPrefix(suffix, action); ok && dynamicMenuModel.MatchString(model) {
			return true
		}
	}
	switch suffix {
	case "/host/upload", "/host/installAgent", "/host/save-header-rows":
		return true
	}
	return false
}
