package host

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/jamesdrando/xlsgo"
	"github.com/xuri/excelize/v2"
	"hiops/internal/cmdb/catalog"
)

const headerCatalog = "cmdb_header_rows_t"
const defaultHostHeaders = "host_innerip-host_name-os_username-cpu-memory_size-disk_size-os_info-uname"

var workbookColumns = strings.Fields("host_innerip host_name os_username cpu memory_size disk_size os_info uname")

func hostHeaders(ctx context.Context, q catalog.Reader, app string) (catalog.Doc, error) {
	p := catalog.Where(headerCatalog)
	p.Match("appid", app)
	row, err := catalog.First(ctx, q, p)
	if err != nil || row != nil {
		return row, err
	}
	if app != catalog.SystemApp {
		p = catalog.Where(headerCatalog)
		p.Match("appid", catalog.SystemApp)
		return catalog.First(ctx, q, p)
	}
	return nil, nil
}

func headerValues(v any) ([]string, error) {
	var out []string
	switch x := v.(type) {
	case string:
		if catalog.HasText(x) {
			out = strings.FieldsFunc(x, func(r rune) bool { return r == '-' || r == ',' })
		}
	case []any:
		for _, item := range x {
			value, ok := item.(string)
			if !ok {
				return nil, catalog.Invalid("表头字段必须为字符串")
			}
			out = append(out, value)
		}
	case []string:
		out = x
	}
	checked := make([]string, 0, len(out))
	seen := map[string]bool{}
	for _, key := range out {
		key = strings.TrimSpace(key)
		if key != "" && len(key) <= 64 && !seen[key] {
			checked = append(checked, key)
			seen[key] = true
		}
	}
	if len(checked) > 256 {
		return nil, catalog.Invalid("表头字段过多")
	}
	return checked, nil
}

func requestedHeaders(in catalog.Doc) any {
	for _, key := range []string{"headerRows", "header_rows", "columnNames"} {
		if v := in[key]; v != nil {
			return v
		}
	}
	return nil
}

func (s service) HostHeaderView(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/fine-header-rows") {
		row, err := hostHeaders(r.Context(), s.DB, catalog.RequestApp(r))
		if err != nil {
			catalog.WriteJSON(w, r, catalog.Failure(err))
			return
		}
		headers := defaultHostHeaders
		if row != nil {
			values, err := headerValues(row["headerRows"])
			if err != nil {
				catalog.WriteJSON(w, r, catalog.Failure(err))
				return
			}
			headers = strings.Join(values, "-")
		}
		catalog.WriteJSON(w, r, catalog.Success(headers))
		return
	}
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/fine-template-headers") {
			p := catalog.Where(headerCatalog)
			p.Add("payload->>'appid' IN ('cmdb_system',?)", catalog.RequestApp(r))
			if id := in.Str("id"); catalog.HasText(id) {
				p.Add("id=?", id)
			}
			return catalog.AssetList(r.Context(), s.DB, p, "seq", nil)
		}
		return catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, _ string) (catalog.Result, error) {
			values, err := headerValues(requestedHeaders(in))
			if err != nil {
				return catalog.Result{}, err
			}
			if len(values) == 0 {
				return catalog.Result{}, catalog.Invalid("表头字段不能为空")
			}
			p := catalog.Where(headerCatalog)
			p.Match("appid", app)
			row, err := catalog.First(ctx, tx, p)
			if err != nil {
				return catalog.Result{}, err
			}
			id := catalog.NewID(true)
			if row != nil {
				id = row.Str("id")
			}
			return catalog.Success(nil), catalog.Persist(ctx, tx, headerCatalog, catalog.Doc{"id": id, "appid": app, "headerRows": values, "header_rows": values}, true)
		})
	})
}

func workbookProperties(ctx context.Context, q catalog.Reader, app string) ([]catalog.Doc, error) {
	p := catalog.Where(catalog.ColumnsKind)
	p.Match("uniqueId", "m_host")
	p.Add("payload->>'appid' IN ('cmdb_system',?)", app)
	return catalog.Many(ctx, q, p, "seq", catalog.SearchLimit, 0)
}

func (s service) HostWorkbook(w http.ResponseWriter, r *http.Request) {
	ctx, app := r.Context(), catalog.RequestApp(r)
	in := catalog.AssetQuery(r)
	operation := path.Base(r.URL.Path)
	if r.Method == http.MethodPost {
		if err := catalog.DecodeJSON(w, r, &in); err != nil || in == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	if operation == "download" && !catalog.HasText(in.Str("appid")) {
		http.Error(w, "required param appId can't be null", http.StatusBadRequest)
		return
	}
	if operation == "download" && !catalog.HasText(in.Str("columnNames")) {
		http.Error(w, "required param columnNames can't be null", http.StatusBadRequest)
		return
	}
	properties, err := workbookProperties(ctx, s.DB, app)
	if err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(err))
		return
	}
	labels := map[string]string{}
	for _, item := range properties {
		labels[item.Str("propertyId")] = item.Str("propertyName")
	}
	keys, err := headerValues(requestedHeaders(in))
	if err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(err))
		return
	}
	if len(keys) == 0 {
		config, err := hostHeaders(ctx, s.DB, app)
		if err != nil {
			catalog.WriteJSON(w, r, catalog.Failure(err))
			return
		}
		keys = workbookColumns
		if config != nil {
			keys, err = headerValues(config["headerRows"])
			if err != nil {
				catalog.WriteJSON(w, r, catalog.Failure(err))
				return
			}
		}
	}
	data := []catalog.Doc{}
	switch operation {
	case "download":
		p := catalog.AssetPredicate(managedHosts, app, in)
		data, err = catalog.Many(ctx, s.DB, p, "seq", catalog.SearchLimit, 0)
		if err != nil {
			catalog.WriteJSON(w, r, catalog.Failure(err))
			return
		}
	case "downloadDetail":
		if rows, ok := in["detail"].([]any); ok {
			for _, raw := range rows {
				if value, ok := raw.(map[string]any); ok {
					data = append(data, catalog.Doc(value))
				}
			}
		}
	}
	var encoded bytes.Buffer
	if operation == "download" && len(data) == 0 {
		empty := excelize.NewFile()
		defer empty.Close()
		err = empty.Write(&encoded)
	} else {
		err = writeHostWorkbook(&encoded, keys, labels, data)
	}
	if err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(err))
		return
	}
	fileName := "hostmodel"
	if operation == "download" {
		fileName = "host"
	}
	header := mime.FormatMediaType("attachment", map[string]string{"filename": fmt.Sprintf("%s-%d.xls", fileName, time.Now().UnixMilli())})
	w.Header().Set("Content-Disposition", header)
	w.Header().Set("Content-Type", "application/octet-stream")
	if r.Method != http.MethodHead {
		_, _ = w.Write(encoded.Bytes())
	}
}

func writeHostWorkbook(w io.Writer, keys []string, labels map[string]string, data []catalog.Doc) error {
	book := xlsgo.NewWorkbook()
	sheet := book.ActiveSheet()
	header := make([]any, len(keys))
	for i, key := range keys {
		header[i] = key
		if label := labels[key]; catalog.HasText(label) {
			header[i] = label
		}
	}
	if err := sheet.AppendRow(header...); err != nil {
		return err
	}
	if err := sheet.SetRowStyle(0, xlsgo.Style{Font: xlsgo.Font{Bold: true}}); err != nil {
		return err
	}
	for _, row := range data {
		line := make([]any, len(keys))
		for column, key := range keys {
			line[column] = catalog.JavaValue(row[key])
		}
		if err := sheet.AppendRow(line...); err != nil {
			return err
		}
	}
	_, err := book.WriteTo(w)
	return err
}

var compoundMagic = [8]byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}

func readHostWorkbook(input io.Reader) ([][]string, error) {
	reader := bufio.NewReader(input)
	prefix, err := reader.Peek(len(compoundMagic))
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(prefix, compoundMagic[:]) {
		book, err := excelize.OpenReader(reader, excelize.Options{UnzipSizeLimit: 48 << 20, UnzipXMLSizeLimit: 16 << 20, RawCellValue: true})
		if err != nil {
			return nil, err
		}
		defer book.Close()
		return book.GetRows(book.GetSheetName(0))
	}
	book, err := xlsgo.Read(reader)
	if err != nil {
		return nil, err
	}
	sheet := book.Sheet(0)
	if sheet == nil {
		return nil, nil
	}
	bounds, ok := sheet.Bounds()
	if !ok {
		return nil, nil
	}
	// The first worksheet is a host table. Keep a row at its original offset
	// so sparse worksheets still use the first row as the header.
	values := make([][]string, 0, bounds.LastRow+1)
	for i := 0; i <= bounds.LastRow; i++ {
		cells, err := sheet.Row(i)
		if err != nil {
			return nil, err
		}
		line := make([]string, len(cells))
		for col, value := range cells {
			line[col] = catalog.JavaValue(value)
		}
		values = append(values, line)
	}
	return values, nil
}

func (s service) ImportHostWorkbook(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	file, head, err := r.FormFile("file")
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("required param file is blank.")))
		return
	}
	defer file.Close()
	switch strings.ToLower(path.Ext(head.Filename)) {
	case ".xls", ".xlsx":
	default:
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("file must xls or xlsx")))
		return
	}
	matrix, err := readHostWorkbook(file)
	if err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("读取主机工作簿失败")))
		return
	}
	if len(matrix) < 2 {
		catalog.WriteJSON(w, r, catalog.Success([]catalog.Doc{}))
		return
	}
	out, err := catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
		properties, err := workbookProperties(ctx, tx, app)
		if err != nil {
			return catalog.Result{}, err
		}
		labels := map[string]string{"主机名称": "host_name", "主机名": "host_name", "主机内网IP": "host_innerip", "内网IP": "host_innerip"}
		for _, item := range properties {
			labels[item.Str("propertyName")] = item.Str("propertyId")
		}
		data := []catalog.Doc{}
		for _, row := range matrix[1:] {
			in := catalog.Doc{}
			for i, value := range row {
				if i >= len(matrix[0]) {
					break
				}
				name := strings.TrimSpace(matrix[0][i])
				if mapped, ok := labels[name]; ok {
					name = mapped
				}
				switch name {
				case "", "id", "appid", "created_date", "created_by", "last_updated_date", "last_updated_by":
				default:
					in[name] = strings.TrimSpace(value)
				}
			}
			if len(in) == 0 {
				continue
			}
			if !catalog.HasText(in.Str("host_name")) || !catalog.HasText(in.Str("host_innerip")) {
				in["error"] = "主机名称或者ip为空!"
				data = append(data, in)
				continue
			}
			existing, err := FindHostMatch(ctx, tx, app, in.Str("host_name"), in.Str("host_innerip"))
			if err != nil {
				return catalog.Result{}, err
			}
			if existing != nil {
				in["error"] = "主机已存在!"
				data = append(data, in)
				continue
			}
			project := r.PathValue("project")
			if project == "" {
				project = app
			}
			saved, err := SaveManagedHostWithSource(ctx, tx, project, app, actor, in, catalog.FieldSourceImported)
			if err != nil {
				msg, ok := catalog.BusinessErrorMessage(err)
				if !ok {
					return catalog.Result{}, err
				}
				in["error"] = msg
			} else {
				in = saved
			}
			data = append(data, in)
		}
		return catalog.Success(data), nil
	})
	if err != nil {
		out = catalog.Failure(err)
	}
	catalog.WriteJSON(w, r, out)
}
