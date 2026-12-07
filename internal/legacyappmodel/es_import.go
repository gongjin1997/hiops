package legacyappmodel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// AppDeployESImportScope is resolved by the offline caller from the selected
// environment. The DB must already be scoped to its registered business schema.
// Only source applications explicitly listed here may map to that environment.
type AppDeployESImportScope struct {
	App        string
	SourceApps []string
}

type AppDeployESImportResult struct {
	Imported               int `json:"imported"`
	Existing               int `json:"existing"`
	Enriched               int `json:"enriched,omitempty"`
	DNSReceiptsEnriched    int `json:"dnsReceiptsEnriched,omitempty"`
	GaussTasksEnriched     int `json:"gaussTasksEnriched,omitempty"`
	ReportReceiptsEnriched int `json:"reportReceiptsEnriched,omitempty"`
}

type esImportHit struct {
	key          esImportKey
	doc          document
	sourceApp    string
	csbDeployJob string
	line         int
}

type esImportKey struct {
	family string
	id     string
}

const esImportPending = "pending-review"
const historicalReportHTTPStatus = "historicalReportHTTPStatus"

// ImportAppDeployES accepts a single batch of Elasticsearch hit objects, one
// per NDJSON line. It uses the existing model write lock and never calls a
// provider. The returned counts apply to a successfully committed batch.
func ImportAppDeployES(ctx context.Context, db *sql.DB, scope AppDeployESImportScope, input io.Reader) (AppDeployESImportResult, error) {
	var result AppDeployESImportResult
	if db == nil {
		return result, errors.New("缺少有效的 AppDeploy 导入环境")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return result, esImportDatabaseError(err)
	}
	defer tx.Rollback()
	result, err = ImportAppDeployESTx(ctx, tx, scope, input)
	if err != nil {
		return AppDeployESImportResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return AppDeployESImportResult{}, esImportDatabaseError(err)
	}
	return result, nil
}

// ImportAppDeployESTx imports into the caller's selected environment
// transaction. The caller commits it or rolls it back, including any schema
// setup. The batch is atomic inside that transaction.
func ImportAppDeployESTx(ctx context.Context, tx *sql.Tx, scope AppDeployESImportScope, input io.Reader) (result AppDeployESImportResult, err error) {
	if tx == nil || input == nil || !validCloudComputeID(scope.App) {
		return result, errors.New("缺少有效的 AppDeploy 导入环境")
	}
	apps := map[string]bool{scope.App: true}
	for _, app := range scope.SourceApps {
		if !validCloudComputeID(app) {
			return result, errors.New("原应用绑定无效")
		}
		apps[app] = true
	}
	hits, err := readESImportHits(ctx, input)
	if err != nil {
		return result, err
	}
	if err := lockModelWrites(ctx, tx); err != nil {
		return result, esImportDatabaseError(err)
	}
	const savepoint = "liveops_import_appdeploy_es"
	if _, err := tx.ExecContext(ctx, "SAVEPOINT "+savepoint); err != nil {
		return result, esImportDatabaseError(err)
	}
	defer func() {
		if err != nil {
			_, _ = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+savepoint)
		}
		if _, releaseErr := tx.ExecContext(ctx, "RELEASE SAVEPOINT "+savepoint); err == nil && releaseErr != nil {
			result, err = AppDeployESImportResult{}, esImportDatabaseError(releaseErr)
		}
	}()
	if err := validateESImportRelations(ctx, tx, scope.App, apps, hits); err != nil {
		if _, ok := esImportSQLState(err); ok {
			err = esImportDatabaseError(err)
		}
		return result, err
	}
	for _, h := range hits {
		h.doc["appId"] = scope.App
		h.doc["esImportSourceApp"] = h.sourceApp
		h.doc["esImportState"] = esImportPending
		encoded, err := json.Marshal(h.doc)
		if err != nil {
			return AppDeployESImportResult{}, err
		}
		digest := sha256.Sum256(encoded)
		h.doc["esImportDigest"] = hex.EncodeToString(digest[:])
		encoded, err = json.Marshal(h.doc)
		if err != nil {
			return AppDeployESImportResult{}, err
		}
		update, err := tx.ExecContext(ctx, "INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3) ON CONFLICT(family,id) DO NOTHING", h.key.family, h.key.id, encoded)
		if err != nil {
			return AppDeployESImportResult{}, esImportDatabaseError(err)
		}
		count, err := update.RowsAffected()
		if err != nil {
			return AppDeployESImportResult{}, esImportDatabaseError(err)
		}
		if count == 1 {
			if err := saveCSBDeploymentImportReference(ctx, tx, scope.App, h); err != nil {
				return AppDeployESImportResult{}, err
			}
			result.Imported++
			continue
		}
		var same bool
		if err := tx.QueryRowContext(ctx, "SELECT coalesce(payload->>'appId'=$3 AND payload->>'esImportDigest'=$4,false) FROM liveops_deployment_doc WHERE family=$1 AND id=$2", h.key.family, h.key.id, scope.App, h.doc.string("esImportDigest")).Scan(&same); err != nil {
			return AppDeployESImportResult{}, esImportDatabaseError(err)
		}
		receiptField := "csbOrderReceipt"
		if h.doc.string(historicalDNSDeployID) != "" {
			receiptField = historicalDNSDeployID
		} else if h.doc.string(historicalGaussTag) != "" {
			receiptField = historicalGaussTag
		} else if h.doc.string(historicalReportHTTPStatus) != "" {
			receiptField = historicalReportHTTPStatus
		}
		if !same && h.doc.string(receiptField) != "" {
			// Earlier importers discarded these provider identifiers. Enrich
			// only the exact same still-pending projection in this transaction.
			enriched, err := enrichESImportReceipt(ctx, tx, scope.App, h, receiptField)
			if err != nil {
				return AppDeployESImportResult{}, esImportDatabaseError(err)
			}
			if enriched {
				switch receiptField {
				case historicalDNSDeployID:
					result.DNSReceiptsEnriched++
				case historicalGaussTag:
					result.GaussTasksEnriched++
				case historicalReportHTTPStatus:
					result.ReportReceiptsEnriched++
				default:
					result.Enriched++
				}
				continue
			}
		}
		if !same {
			return AppDeployESImportResult{}, esImportError(h, "与现有文档冲突")
		}
		if err := saveCSBDeploymentImportReference(ctx, tx, scope.App, h); err != nil {
			return AppDeployESImportResult{}, err
		}
		result.Existing++
	}
	return result, nil
}

func enrichESImportReceipt(ctx context.Context, tx *sql.Tx, app string, h *esImportHit, field string) (bool, error) {
	previous := make(document, len(h.doc))
	for key, value := range h.doc {
		if key != field && key != "esImportDigest" {
			previous[key] = value
		}
	}
	raw, err := json.Marshal(previous)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(raw)
	updated, err := tx.ExecContext(ctx, `UPDATE liveops_deployment_doc
SET payload=payload || jsonb_build_object($5::text,$6::text,'esImportDigest',$7::text)
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'esImportDigest'=$4
  AND payload->>'esImportState'='pending-review' AND NOT (payload ? $5::text)`,
		h.key.family, h.key.id, app, hex.EncodeToString(sum[:]), field, h.doc.string(field), h.doc.string("esImportDigest"))
	if err != nil {
		return false, err
	}
	count, err := updated.RowsAffected()
	return count == 1, err
}

// Keep only the projected rows and identifiers needed for out-of-order links.
// Raw input and discarded fields are held for at most one line at a time.
func readESImportHits(ctx context.Context, input io.Reader) ([]*esImportHit, error) {
	reader := bufio.NewReaderSize(input, 64<<10)
	var hits []*esImportHit
	seen := make(map[esImportKey]bool)
	for line := 1; ; line++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, readErr := reader.ReadBytes('\n')
		final := errors.Is(readErr, io.EOF)
		if readErr != nil && !final {
			return nil, fmt.Errorf("无法读取 ES 导入第 %d 行", line)
		}
		raw := bytes.TrimSpace(row)
		if len(raw) != 0 {
			h, err := parseESImportHit(line, raw)
			if err != nil {
				return nil, err
			}
			if seen[h.key] {
				return nil, esImportError(h, "批内重复文档")
			}
			hits = append(hits, h)
			seen[h.key] = true
		}
		if final {
			break
		}
	}
	if len(hits) == 0 {
		return nil, errors.New("导入批次没有 ES 命中")
	}
	return hits, nil
}

func parseESImportHit(line int, raw []byte) (*esImportHit, error) {
	data, err := decodeESImportObject(raw)
	if err != nil {
		return nil, fmt.Errorf("第 %d 行不是有效的 ES 命中对象", line)
	}
	h := &esImportHit{key: esImportKey{data.string("_index"), data.string("_id")}, line: line}
	source := objectField(data, "_source")
	if source == nil || !validHistoricalEC2ID(h.key.id) {
		return nil, esImportError(h, "缺少有效 _id 或 _source")
	}
	h.doc, err = projectESImportDocument(h.key, source)
	if err != nil {
		return nil, esImportError(h, err.Error())
	}
	if h.key.family == resourceTaskFamily && h.doc.string("taskType") == "deployApp" {
		h.csbDeployJob, err = wrappedCSBDeploymentJobID(source["execResult"])
		if err != nil {
			return nil, esImportError(h, err.Error())
		}
	}
	return h, nil
}

func esImportSQLState(err error) (string, bool) {
	var dbError interface{ SQLState() string }
	if !errors.As(err, &dbError) {
		return "", false
	}
	code := dbError.SQLState()
	if len(code) != 5 || strings.IndexFunc(code, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'A' || r > 'Z')
	}) != -1 {
		return "", true
	}
	return code, true
}

func esImportDatabaseError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	}
	if code, _ := esImportSQLState(err); code != "" {
		return fmt.Errorf("AppDeploy 导入数据库操作失败（SQLSTATE %s）", code)
	}
	// Never wrap the database error, which can carry row contents in Detail,
	// Hint, or a trigger's Message.
	return errors.New("AppDeploy 导入数据库操作失败")
}

func esImportError(h *esImportHit, message string) error {
	return fmt.Errorf("ES 导入第 %d 行：%s", h.line, message)
}

// Decode a bounded JSON value and reject duplicate keys at every depth.
func decodeESImportObject(raw []byte) (document, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	v, err := readESImportValue(d, 0)
	obj, ok := v.(map[string]any)
	if err != nil || !ok {
		return nil, errors.New("对象结构无效")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("对象后仍有内容")
	}
	return obj, nil
}

func readESImportValue(d *json.Decoder, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("JSON 层级过深")
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		obj := make(map[string]any)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if _, seen := obj[name]; !ok || seen || strings.ContainsRune(name, 0) {
				return nil, errors.New("JSON 对象键重复或无效")
			}
			obj[name], err = readESImportValue(d, depth+1)
			if err != nil {
				return nil, err
			}
		}
		_, err = d.Token()
		return obj, err
	case json.Delim('['):
		var elements = make([]any, 0)
		for d.More() {
			value, err := readESImportValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			elements = append(elements, value)
		}
		_, err = d.Token()
		return elements, err
	default:
		if raw, ok := t.(string); ok && strings.ContainsRune(raw, 0) {
			return nil, errors.New("JSON 文本含空字符")
		}
		return t, nil
	}
}
