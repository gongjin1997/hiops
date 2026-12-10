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
)

const headerCatalog = "cmdb_header_rows_t"
const defaultHostHeaders = "host_innerip-host_name-os_username-cpu-memory_size-disk_size-os_info-uname"

var workbookColumns = strings.Fields("host_innerip host_name os_username cpu memory_size disk_size os_info uname")

func hostHeaders(ctx context.Context, q reader, app string) (doc, error) {
	p := where(headerCatalog)
	p.Match("appid", app)
	row, err := first(ctx, q, p)
	if err != nil || row != nil {
		return row, err
	}
	if app != systemApp {
		p = where(headerCatalog)
		p.Match("appid", systemApp)
		return first(ctx, q, p)
	}
	return nil, nil
}

func headerValues(v any) ([]string, error) {
	var out []string
	switch x := v.(type) {
	case string:
		if hasText(x) {
			out = strings.FieldsFunc(x, func(r rune) bool { return r == '-' || r == ',' })
		}
	case []any:
		for _, item := range x {
			value, ok := item.(string)
			if !ok {
				return nil, invalid("表头字段必须为字符串")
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
		return nil, invalid("表头字段过多")
	}
	return checked, nil
}

func requestedHeaders(in doc) any {
	for _, key := range []string{"headerRows", "header_rows", "columnNames"} {
		if v := in[key]; v != nil {
			return v
		}
	}
	return nil
}

func (s service) hostHeaderView(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/fine-header-rows") {
		row, err := hostHeaders(r.Context(), s.DB, requestApp(r))
		if err != nil {
			writeJSON(w, r, failure(err))
			return
		}
		headers := defaultHostHeaders
		if row != nil {
			values, err := headerValues(row["headerRows"])
			if err != nil {
				writeJSON(w, r, failure(err))
				return
			}
			headers = strings.Join(values, "-")
		}
		writeJSON(w, r, success(headers))
		return
	}
	assetHandler(s, w, r, func(in doc) (result, error) {
		if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/fine-template-headers") {
			p := where(headerCatalog)
			p.Add("payload->>'appid' IN ('cmdb_system',?)", requestApp(r))
			if id := in.Str("id"); hasText(id) {
				p.Add("id=?", id)
			}
			return assetList(r.Context(), s.DB, p, "seq", nil)
		}
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, _ string) (result, error) {
			values, err := headerValues(requestedHeaders(in))
			if err != nil {
				return result{}, err
			}
			if len(values) == 0 {
				return result{}, invalid("表头字段不能为空")
			}
			p := where(headerCatalog)
			p.Match("appid", app)
			row, err := first(ctx, tx, p)
			if err != nil {
				return result{}, err
			}
			id := newID(true)
			if row != nil {
				id = row.Str("id")
			}
			return success(nil), persist(ctx, tx, headerCatalog, doc{"id": id, "appid": app, "headerRows": values, "header_rows": values}, true)
		})
	})
}

func workbookProperties(ctx context.Context, q reader, app string) ([]doc, error) {
	p := where(columns)
	p.Match("uniqueId", "m_host")
	p.Add("payload->>'appid' IN ('cmdb_system',?)", app)
	return many(ctx, q, p, "seq", searchLimit, 0)
}

func (s service) hostWorkbook(w http.ResponseWriter, r *http.Request) {
	ctx, app := r.Context(), requestApp(r)
	in := assetQuery(r)
	operation := path.Base(r.URL.Path)
	if r.Method == http.MethodPost {
		if err := decodeJSON(w, r, &in); err != nil || in == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	if operation == "download" && !hasText(in.Str("appid")) {
		http.Error(w, "required param appId can't be null", http.StatusBadRequest)
		return
	}
	if operation == "download" && !hasText(in.Str("columnNames")) {
		http.Error(w, "required param columnNames can't be null", http.StatusBadRequest)
		return
	}
	properties, err := workbookProperties(ctx, s.DB, app)
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	labels := map[string]string{}
	for _, item := range properties {
		labels[item.Str("propertyId")] = item.Str("propertyName")
	}
	keys, err := headerValues(requestedHeaders(in))
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	if len(keys) == 0 {
		config, err := hostHeaders(ctx, s.DB, app)
		if err != nil {
			writeJSON(w, r, failure(err))
			return
		}
		keys = workbookColumns
		if config != nil {
			keys, err = headerValues(config["headerRows"])
			if err != nil {
				writeJSON(w, r, failure(err))
				return
			}
		}
	}
	data := []doc{}
	switch operation {
	case "download":
		p := assetPredicate(managedHosts, app, in)
		data, err = many(ctx, s.DB, p, "seq", searchLimit, 0)
		if err != nil {
			writeJSON(w, r, failure(err))
			return
		}
	case "downloadDetail":
		if rows, ok := in["detail"].([]any); ok {
			for _, raw := range rows {
				if value, ok := raw.(map[string]any); ok {
					data = append(data, doc(value))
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
		writeJSON(w, r, failure(err))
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

func writeHostWorkbook(w io.Writer, keys []string, labels map[string]string, data []doc) error {
	book := xlsgo.NewWorkbook()
	sheet := book.ActiveSheet()
	header := make([]any, len(keys))
	for i, key := range keys {
		header[i] = key
		if label := labels[key]; hasText(label) {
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
			line[column] = javaValue(row[key])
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
			line[col] = javaValue(value)
		}
		values = append(values, line)
	}
	return values, nil
}

func (s service) importHostWorkbook(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	file, head, err := r.FormFile("file")
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		writeJSON(w, r, failure(invalid("required param file is blank.")))
		return
	}
	defer file.Close()
	switch strings.ToLower(path.Ext(head.Filename)) {
	case ".xls", ".xlsx":
	default:
		writeJSON(w, r, failure(invalid("file must xls or xlsx")))
		return
	}
	matrix, err := readHostWorkbook(file)
	if err != nil {
		writeJSON(w, r, failure(invalid("读取主机工作簿失败")))
		return
	}
	if len(matrix) < 2 {
		writeJSON(w, r, success([]doc{}))
		return
	}
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		properties, err := workbookProperties(ctx, tx, app)
		if err != nil {
			return result{}, err
		}
		labels := map[string]string{"主机名称": "host_name", "主机名": "host_name", "主机内网IP": "host_innerip", "内网IP": "host_innerip"}
		for _, item := range properties {
			labels[item.Str("propertyName")] = item.Str("propertyId")
		}
		data := []doc{}
		for _, row := range matrix[1:] {
			in := doc{}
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
			if !hasText(in.Str("host_name")) || !hasText(in.Str("host_innerip")) {
				in["error"] = "主机名称或者ip为空!"
				data = append(data, in)
				continue
			}
			existing, err := findHostMatch(ctx, tx, app, in.Str("host_name"), in.Str("host_innerip"))
			if err != nil {
				return result{}, err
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
			saved, err := saveManagedHostWithSource(ctx, tx, project, app, actor, in, FieldSourceImported)
			if err != nil {
				if !IsBusinessError(err) {
					return result{}, err
				}
				in["error"] = err.Error()
			} else {
				in = saved
			}
			data = append(data, in)
		}
		return success(data), nil
	})
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}
