package legacydelivery

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"liveops/internal/legacymodel"
)

const specificationSheet = "serviceSpecification"

var specificationColumns = []column{
	{key: "serviceName", title: "服务名称", width: 20}, {key: "appId", title: "APPID", width: 35},
	{key: "templateMatch", title: "资源栈匹配", width: 20}, {key: "parameterName", title: "参数名", width: 15},
	{key: "cpuApply", title: "cpu申请值", width: 15}, {key: "cpuLimit", title: "cpu限制值", width: 15},
	{key: "memoryApply", title: "内存申请值", width: 15}, {key: "memoryLimit", title: "内存限制值", width: 15},
	{key: "nodeApply", title: "实例申请值", width: 15}, {key: "description", title: "描述", width: 20},
}

var specificationColumnsV535 = append(append([]column(nil), specificationColumns...),
	column{key: "specificationType", title: "规格类型", width: 15},
	column{key: "enableTag", title: "是否生效", width: 12},
)

func (s service) registerSpecificationBooks(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	mountExact(mux, wrap, http.MethodGet, SpecificationPrefix+"/export/all", s.exportSpecifications)
	mountExact(mux, wrap, http.MethodPost, SpecificationPrefix+"/import/file", s.importSpecificationFile)
	mountExact(mux, wrap, http.MethodPost, SpecificationPrefix+"/import/obs", func(w http.ResponseWriter, r *http.Request) {
		s.importSpecificationOBS(w, r, opts)
	})
}

func (s service) exportSpecifications(w http.ResponseWriter, r *http.Request) {
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		legacymodel.Write(w, r, dbError())
		return
	}
	defer tx.Rollback()
	rows, err := specificationRows(r.Context(), tx, " ORDER BY service_name,app_id,template_match,parameter_name,id LIMIT 100000")
	if err != nil {
		legacymodel.Write(w, r, dbError())
		return
	}
	if len(rows) == 0 {
		legacymodel.Write(w, r, bad("导出服务规格出错：服务规格没有数据，不能导出"))
		return
	}
	items := make([]object, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.payload())
	}
	cols := specificationColumns
	if specV535Enabled(r.Context(), tx) {
		cols = specificationColumnsV535
	}
	sendPreparationBook(w, r, specificationSheet, specificationSheet, cols, items)
}

func (s service) importSpecificationFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, preparationBookLimit)
	file, _, err := r.FormFile("file")
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		legacymodel.Write(w, r, systemError())
		return
	}
	defer file.Close()
	s.importSpecificationBook(w, r, file)
}

func (s service) importSpecificationOBS(w http.ResponseWriter, r *http.Request, opts Options) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, preparationBookLimit))
	if err != nil {
		legacymodel.Write(w, r, systemError())
		return
	}
	value, problem := legacymodel.ParseJSON(string(raw), '{')
	if problem != "" {
		legacymodel.Write(w, r, bad(problem+"  请检查参数中的JSON类型参数"))
		return
	}
	data := asObject(value)
	if data == nil {
		legacymodel.Write(w, r, result{Code: "201", Message: "api请求数据解析失败"})
		return
	}
	key := str(data["filePath"])
	if key == "" {
		legacymodel.Write(w, r, bad("obs地址不能为空"))
		return
	}
	if strings.HasSuffix(key, "/") {
		legacymodel.Write(w, r, bad("文件路径不能以/结尾"))
		return
	}
	raw, err = opts.Storage.Get(r.Context(), strings.TrimSpace(str(data["bucketName"])), key)
	if err != nil || len(raw) > preparationBookLimit {
		legacymodel.Write(w, r, systemError())
		return
	}
	s.importSpecificationBook(w, r, bytes.NewReader(raw))
}

func (s service) importSpecificationBook(w http.ResponseWriter, r *http.Request, input io.Reader) {
	rows, err := readSpecificationBook(input)
	if err != nil {
		legacymodel.Write(w, r, systemError())
		return
	}
	writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) { return saveSpecificationBook(tx, r, rows) })
}

func readSpecificationBook(input io.Reader) ([]object, error) {
	buffer := bufio.NewReader(input)
	magic, _ := buffer.Peek(4)
	if string(magic) == "PK\x03\x04" || string(magic) == "\xd0\xcf\x11\xe0" {
		return boundedPreparationBookRows(buffer, specificationColumnsV535, 0)
	}
	// The released spreadsheet reader uses CSV when it cannot identify a workbook.
	if bom, _ := buffer.Peek(3); string(bom) == "\xef\xbb\xbf" {
		_, _ = buffer.Discard(3)
	}
	reader := csv.NewReader(buffer)
	reader.FieldsPerRecord = -1
	if _, err := reader.Read(); err != nil && err != io.EOF {
		return nil, err
	}
	var rows []object
	for {
		cells, err := reader.Read()
		if err == io.EOF {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		row := object{}
		for i, value := range cells[:min(len(cells), len(specificationColumnsV535))] {
			if value != "" {
				row[specificationColumnsV535[i].key] = value
			}
		}
		if len(row) != 0 {
			rows = append(rows, row)
		}
	}
}

func saveSpecificationBook(tx *sql.Tx, r *http.Request, rows []object) (result, error) {
	if len(rows) == 0 {
		return bad("服务规格没有数据，不能导入"), nil
	}
	ctx := r.Context()
	if err := lockCatalog(ctx, tx); err != nil {
		return result{}, err
	}
	v535 := specV535Enabled(ctx, tx)
	activeTypeByTemplate := map[string]string{}
	var created, updated int
	for _, row := range rows {
		if failure, ok := validateSpecificationWorkbookRow(row); !ok {
			return failure, nil
		}
		key := specificationKey(row)
		if v535 {
			specType := strings.TrimSpace(str(row["specificationType"]))
			if specType == "" {
				specType = defaultSpecificationType
			}
			row["specificationType"] = specType
			enableTag := strings.TrimSpace(str(row["enableTag"]))
			if enableTag != "0" && enableTag != "1" {
				enableTag = "1"
			}
			row["enableTag"] = enableTag
			key = append(key, specType)
			if enableTag == "1" {
				activeTypeByTemplate[str(row["templateMatch"])] = specType
			}
		}
		id, count, err := matchingSpecification(ctx, tx, key)
		if err != nil {
			return result{}, err
		}
		if count > 1 {
			return bad(duplicateSpecification), nil
		}
		if reason, err := checkSpecificationCatalog(ctx, tx, specificationKey(row)); reason != "" || err != nil {
			return bad(reason), err
		}
		if count == 0 {
			id, err = legacymodel.NewID()
			if err != nil {
				return systemError(), nil
			}
			created++
		} else {
			updated++
		}
		if err := persistSpecification(ctx, tx, id, actor(r), row, count == 1); err != nil {
			return result{}, err
		}
		if v535 {
			if err := recordSpecificationHistory(ctx, tx, id, "", "import", actor(r)); err != nil {
				return result{}, err
			}
		}
	}
	if v535 {
		for tm, activeType := range activeTypeByTemplate {
			if _, err := tx.ExecContext(ctx, `UPDATE `+specificationTable+` SET enable_tag=CASE WHEN coalesce(nullif(specification_type,''),'默认规格')=$2 THEN '1' ELSE '0' END,
 last_updated_by=coalesce(nullif($3,''),last_updated_by),last_updated_time=clock_timestamp()
 WHERE template_match=$1`, tm, activeType, actor(r)); err != nil {
				return result{}, err
			}
		}
	}
	return preparationMessage(fmt.Sprintf("新增服务规格%d条数据，更新服务规格%d条数据", created, updated)), nil
}

func validateSpecificationWorkbookRow(row object) (result, bool) {
	if msg := missingSpecificationFields(row, len(specificationIdentity)); msg != "" {
		return bad(msg), false
	}
	for _, f := range specificationResources {
		if strings.TrimSpace(str(row[f.key])) == "" {
			return bad(f.missing), false
		}
	}
	count := strings.TrimSpace(str(row["nodeApply"]))
	if count == "" {
		return bad("实例申请值不能为空"), false
	}
	if integer, fractional, ok := strings.Cut(count, "."); ok && strings.Trim(fractional, "0") == "" {
		count = integer
	}
	nodes, err := strconv.ParseInt(count, 10, 32)
	if err != nil {
		return systemError(), false
	}
	row["nodeApply"] = nodes
	return checkSpecificationUnits(row, nodes)
}
