package specification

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

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

const specificationSheet = "serviceSpecification"
const SheetName = specificationSheet

var specificationColumns = []wire.Column{
	{Key: "serviceName", Title: "服务名称", Width: 20}, {Key: "appId", Title: "APPID", Width: 35},
	{Key: "templateMatch", Title: "资源栈匹配", Width: 20}, {Key: "parameterName", Title: "参数名", Width: 15},
	{Key: "cpuApply", Title: "cpu申请值", Width: 15}, {Key: "cpuLimit", Title: "cpu限制值", Width: 15},
	{Key: "memoryApply", Title: "内存申请值", Width: 15}, {Key: "memoryLimit", Title: "内存限制值", Width: 15},
	{Key: "nodeApply", Title: "实例申请值", Width: 15}, {Key: "description", Title: "描述", Width: 20},
}

var Columns = specificationColumns

var specificationColumnsV535 = append(append([]wire.Column(nil), specificationColumns...),
	wire.Column{Key: "specificationType", Title: "规格类型", Width: 15},
	wire.Column{Key: "enableTag", Title: "是否生效", Width: 12},
)

func (s service) registerSpecificationBooks(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts wire.Options) {
	wire.MountExact(mux, wrap, http.MethodGet, SpecificationPrefix+"/export/all", s.exportSpecifications)
	wire.MountExact(mux, wrap, http.MethodPost, SpecificationPrefix+"/import/file", s.importSpecificationFile)
	wire.MountExact(mux, wrap, http.MethodPost, SpecificationPrefix+"/import/"+httpx.LegacyStoreType, func(w http.ResponseWriter, r *http.Request) {
		s.importSpecificationObjectStore(w, r, opts)
	})
}

func (s service) exportSpecifications(w http.ResponseWriter, r *http.Request) {
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		wire.Write(w, r, wire.DBError())
		return
	}
	defer tx.Rollback()
	rows, err := Rows(r.Context(), tx, " ORDER BY service_name,app_id,template_match,parameter_name,id LIMIT 100000")
	if err != nil {
		wire.Write(w, r, wire.DBError())
		return
	}
	if len(rows) == 0 {
		wire.Write(w, r, wire.Bad("导出服务规格出错：服务规格没有数据，不能导出"))
		return
	}
	items := make([]wire.Object, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.payload())
	}
	cols := specificationColumns
	if V535Enabled(r.Context(), tx) {
		cols = specificationColumnsV535
	}
	preparation.SendBook(w, r, specificationSheet, specificationSheet, cols, items)
}

func (s service) importSpecificationFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, preparation.BookLimit)
	file, _, err := r.FormFile("file")
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		wire.Write(w, r, wire.SystemError())
		return
	}
	defer file.Close()
	s.importSpecificationBook(w, r, file)
}

func (s service) importSpecificationObjectStore(w http.ResponseWriter, r *http.Request, opts wire.Options) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, preparation.BookLimit))
	if err != nil {
		wire.Write(w, r, wire.SystemError())
		return
	}
	value, problem := wire.ParseJSON(string(raw), '{')
	if problem != "" {
		wire.Write(w, r, wire.Bad(problem+"  请检查参数中的JSON类型参数"))
		return
	}
	data := wire.AsObject(value)
	if data == nil {
		wire.Write(w, r, wire.Result{Code: "201", Message: "api请求数据解析失败"})
		return
	}
	key := wire.Str(data["filePath"])
	if key == "" {
		wire.Write(w, r, wire.Bad("对象存储地址不能为空"))
		return
	}
	if strings.HasSuffix(key, "/") {
		wire.Write(w, r, wire.Bad("文件路径不能以/结尾"))
		return
	}
	raw, err = opts.Storage.Get(r.Context(), strings.TrimSpace(wire.Str(data["bucketName"])), key)
	if err != nil || len(raw) > preparation.BookLimit {
		wire.Write(w, r, wire.SystemError())
		return
	}
	s.importSpecificationBook(w, r, bytes.NewReader(raw))
}

func (s service) importSpecificationBook(w http.ResponseWriter, r *http.Request, input io.Reader) {
	rows, err := readSpecificationBook(input)
	if err != nil {
		wire.Write(w, r, wire.SystemError())
		return
	}
	preparation.WriteTx(s.Service, w, r, func(tx *sql.Tx) (wire.Result, error) { return saveSpecificationBook(tx, r, rows) })
}

func readSpecificationBook(input io.Reader) ([]wire.Object, error) {
	buffer := bufio.NewReader(input)
	magic, _ := buffer.Peek(4)
	if string(magic) == "PK\x03\x04" || string(magic) == "\xd0\xcf\x11\xe0" {
		return preparation.BoundedBookRows(buffer, specificationColumnsV535, 0)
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
	var rows []wire.Object
	for {
		cells, err := reader.Read()
		if err == io.EOF {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		row := wire.Object{}
		for i, value := range cells[:min(len(cells), len(specificationColumnsV535))] {
			if value != "" {
				row[specificationColumnsV535[i].Key] = value
			}
		}
		if len(row) != 0 {
			rows = append(rows, row)
		}
	}
}

func saveSpecificationBook(tx *sql.Tx, r *http.Request, rows []wire.Object) (wire.Result, error) {
	if len(rows) == 0 {
		return wire.Bad("服务规格没有数据，不能导入"), nil
	}
	ctx := r.Context()
	if err := preparation.LockCatalog(ctx, tx); err != nil {
		return wire.Result{}, err
	}
	v535 := V535Enabled(ctx, tx)
	activeTypeByTemplate := map[string]string{}
	var created, updated int
	for _, row := range rows {
		if failure, ok := validateSpecificationWorkbookRow(row); !ok {
			return failure, nil
		}
		key := specificationKey(row)
		if v535 {
			specType := strings.TrimSpace(wire.Str(row["specificationType"]))
			if specType == "" {
				specType = defaultSpecificationType
			}
			row["specificationType"] = specType
			enableTag := strings.TrimSpace(wire.Str(row["enableTag"]))
			if enableTag != "0" && enableTag != "1" {
				enableTag = "1"
			}
			row["enableTag"] = enableTag
			key = append(key, specType)
			if enableTag == "1" {
				activeTypeByTemplate[wire.Str(row["templateMatch"])] = specType
			}
		}
		id, count, err := matchingSpecification(ctx, tx, key)
		if err != nil {
			return wire.Result{}, err
		}
		if count > 1 {
			return wire.Bad(duplicateSpecification), nil
		}
		if reason, err := checkSpecificationCatalog(ctx, tx, specificationKey(row)); reason != "" || err != nil {
			return wire.Bad(reason), err
		}
		if count == 0 {
			id, err = wire.NewID()
			if err != nil {
				return wire.SystemError(), nil
			}
			created++
		} else {
			updated++
		}
		if err := persistSpecification(ctx, tx, id, wire.Actor(r), row, count == 1); err != nil {
			return wire.Result{}, err
		}
		if v535 {
			if err := RecordHistory(ctx, tx, id, "", "import", wire.Actor(r)); err != nil {
				return wire.Result{}, err
			}
		}
	}
	if v535 {
		for tm, activeType := range activeTypeByTemplate {
			if _, err := tx.ExecContext(ctx, `UPDATE `+Table+` SET enable_tag=CASE WHEN coalesce(nullif(specification_type,''),'默认规格')=$2 THEN '1' ELSE '0' END,
 last_updated_by=coalesce(nullif($3,''),last_updated_by),last_updated_time=clock_timestamp()
 WHERE template_match=$1`, tm, activeType, wire.Actor(r)); err != nil {
				return wire.Result{}, err
			}
		}
	}
	return wire.PreparationMessage(fmt.Sprintf("新增服务规格%d条数据，更新服务规格%d条数据", created, updated)), nil
}

func validateSpecificationWorkbookRow(row wire.Object) (wire.Result, bool) {
	if msg := missingSpecificationFields(row, len(specificationIdentity)); msg != "" {
		return wire.Bad(msg), false
	}
	for _, f := range specificationResources {
		if strings.TrimSpace(wire.Str(row[f.Key])) == "" {
			return wire.Bad(f.Missing), false
		}
	}
	count := strings.TrimSpace(wire.Str(row["nodeApply"]))
	if count == "" {
		return wire.Bad("实例申请值不能为空"), false
	}
	if integer, fractional, ok := strings.Cut(count, "."); ok && strings.Trim(fractional, "0") == "" {
		count = integer
	}
	nodes, err := strconv.ParseInt(count, 10, 32)
	if err != nil {
		return wire.SystemError(), false
	}
	row["nodeApply"] = nodes
	return checkSpecificationUnits(row, nodes)
}
