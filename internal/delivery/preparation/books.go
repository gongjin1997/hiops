package preparation

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

const BookLimit = 16 << 20
const BookUnzipLimit = 64 << 20
const dictionarySheet = "dataDictionary"
const DictionarySheet = dictionarySheet

var dictionaryColumns = []wire.Column{
	{Key: "id", Title: "id", Width: 22}, {Key: "pid", Title: "父id", Width: 22},
	{Key: "type", Title: "类型", Width: 16}, {Key: "key", Title: "名称", Width: 28},
	{Key: "value", Title: "值", Width: 32}, {Key: "extValue1", Title: "扩展值1", Width: 22},
	{Key: "extValue2", Title: "扩展值2", Width: 22}, {Key: "extValue3", Title: "扩展值3", Width: 22},
	{Key: "description", Title: "描述", Width: 28}, {Key: "createdBy", Title: "创建人", Width: 16},
	{Key: "createdTime", Title: "创建时间", Width: 22}, {Key: "lastUpdatedBy", Title: "修改人", Width: 16},
	{Key: "lastUpdatedTime", Title: "修改时间", Width: 22},
}

var DictionaryColumns = dictionaryColumns

func MakeBook(sheet string, columns []wire.Column, records []wire.Object) (*bytes.Buffer, error) {
	f := excelize.NewFile()
	defer f.Close()
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		return nil, err
	}
	for i, c := range columns {
		letter, _ := excelize.ColumnNumberToName(i + 1)
		if err := f.SetColWidth(sheet, letter, letter, c.Width); err != nil {
			return nil, err
		}
		if err := f.SetCellStr(sheet, letter+"1", c.Title); err != nil {
			return nil, err
		}
	}
	dateStyle, err := f.NewStyle(&excelize.Style{CustomNumFmt: textRef("yyyy-mm-dd hh:mm:ss")})
	if err != nil {
		return nil, err
	}
	for row, data := range records {
		for i, c := range columns {
			v := data[c.Key]
			if v == nil {
				continue
			}
			cell, _ := excelize.CoordinatesToCellName(i+1, row+2)
			if c.Key == "createdTime" || c.Key == "lastUpdatedTime" || c.Key == "beginTime" || c.Key == "endTime" {
				if when, parseErr := time.Parse("2006-01-02 15:04:05", wire.Str(v)); parseErr == nil {
					v = when
					if err := f.SetCellStyle(sheet, cell, cell, dateStyle); err != nil {
						return nil, err
					}
				}
			}
			if err := f.SetCellValue(sheet, cell, v); err != nil {
				return nil, err
			}
		}
	}
	return f.WriteToBuffer()
}

func textRef(s string) *string { return &s }

func BookRows(reader io.Reader, columns []wire.Column) ([]wire.Object, error) {
	return BoundedBookRows(reader, columns, 5000)
}

func BoundedBookRows(reader io.Reader, columns []wire.Column, rowLimit int) ([]wire.Object, error) {
	f, err := OpenBook(reader)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return SheetRows(f, columns, rowLimit, nil)
}

func OpenBook(reader io.Reader) (*excelize.File, error) {
	return excelize.OpenReader(reader, excelize.Options{UnzipSizeLimit: BookUnzipLimit, UnzipXMLSizeLimit: BookLimit, RawCellValue: true})
}

func SheetRows(f *excelize.File, columns []wire.Column, rowLimit int, inlineCells func(int, []string) ([]string, error)) ([]wire.Object, error) {
	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, nil
	}
	rows, err := f.Rows(sheets[0])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rows.Next()
	var records []wire.Object
	for row := 2; rows.Next(); row++ {
		cells, err := rows.Columns()
		if err != nil {
			return nil, err
		}
		if rowLimit > 0 && len(records) >= rowLimit {
			return nil, errors.New("工作簿最多可导入 5000 行")
		}
		if inlineCells != nil {
			cells, err = inlineCells(row, cells)
			if err != nil {
				return nil, err
			}
		}
		item := wire.Object{}
		for i, c := range columns {
			if i >= len(cells) || cells[i] == "" {
				continue
			}
			value := cells[i]
			if c.Key == "createdTime" || c.Key == "lastUpdatedTime" || c.Key == "beginTime" || c.Key == "endTime" {
				if serial, err := strconv.ParseFloat(value, 64); err == nil {
					when, err := excelize.ExcelDateToTime(serial, false)
					if err != nil {
						return nil, err
					}
					value = when.Format("2006-01-02 15:04:05")
				}
			}
			item[c.Key] = value
		}
		if len(item) > 0 {
			records = append(records, item)
		}
	}
	return records, rows.Error()
}

type BookSave func(*sql.Tx, *http.Request, []wire.Object) (wire.Result, error)

type BookSource interface {
	io.ReadSeeker
	io.ReaderAt
}

func RegisterImports(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options, path string, columns []wire.Column, save BookSave) {
	RegisterBookImports(mux, base, wrap, opts, path, func(reader BookSource) ([]wire.Object, error) {
		return BookRows(reader, columns)
	}, save)
}

func RegisterBookImports(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options, path string, read func(BookSource) ([]wire.Object, error), save BookSave) {
	for _, mode := range []string{"file", httpx.LegacyStoreType} {
		wire.MountExact(mux, wrap, "POST", path+"/"+mode, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, BookLimit)
			var reader BookSource
			if mode == "file" {
				f, _, err := r.FormFile("file")
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
				if err != nil {
					wire.Write(w, r, wire.SystemError())
					return
				}
				defer f.Close()
				reader = f
			} else {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					wire.Write(w, r, wire.SystemError())
					return
				}
				data, problem := wire.ParseJSON(string(raw), '{')
				if problem != "" {
					wire.Write(w, r, wire.Bad(problem+"  请检查参数中的JSON类型参数"))
					return
				}
				obj := wire.AsObject(data)
				key := wire.Str(obj["filePath"])
				if strings.TrimSpace(key) == "" {
					wire.Write(w, r, wire.Bad("文件路径不能为空"))
					return
				}
				if strings.HasSuffix(key, "/") {
					wire.Write(w, r, wire.Bad("文件路径不能以/结尾"))
					return
				}
				raw, err = opts.Storage.GetLimited(r.Context(), wire.Str(obj["bucketName"]), key, BookLimit)
				if err != nil || len(raw) > BookLimit {
					wire.Write(w, r, wire.SystemError())
					return
				}
				reader = bytes.NewReader(raw)
			}
			records, err := read(reader)
			if err != nil {
				wire.Write(w, r, wire.SystemError())
				return
			}
			WriteTx(base, w, r, func(tx *sql.Tx) (wire.Result, error) { return save(tx, r, records) })
		})
	}
}

func WriteTx(s wire.Service, w http.ResponseWriter, r *http.Request, f func(*sql.Tx) (wire.Result, error)) {
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		wire.Write(w, r, wire.DBError())
		return
	}
	defer tx.Rollback()
	out, err := f(tx)
	if err == nil && out.Code == "200" {
		err = tx.Commit()
	}
	if err != nil {
		out = wire.DBError()
	}
	wire.Write(w, r, out)
}

func SendBook(w http.ResponseWriter, r *http.Request, name, sheet string, columns []wire.Column, rows []wire.Object) {
	buf, err := MakeBook(sheet, columns, rows)
	if err != nil {
		wire.Write(w, r, wire.SystemError())
		return
	}
	w.Header().Set("Content-Type", "application/vnd.ms-excel;charset=UTF-8")
	w.Header().Set("Content-Disposition", "attachment;filename="+name+".xlsx")
	if r.Method != "HEAD" {
		_, _ = w.Write(buf.Bytes())
	}
}

func (s service) registerDictionaryBooks(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts wire.Options) {
	wire.MountExact(mux, wrap, "GET", ConfigPrefix+"/export/all", func(w http.ResponseWriter, r *http.Request) {
		tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			wire.Write(w, r, wire.DBError())
			return
		}
		defer tx.Rollback()
		rows, err := Rows(r.Context(), tx, dictionaryFields, dictionaryTable, " WHERE namespace='delivery' ORDER BY parent_id,code LIMIT 1000")
		if err != nil {
			wire.Write(w, r, wire.DBError())
			return
		}
		if len(rows) == 0 {
			wire.Write(w, r, wire.Bad("导出数据字典出错：数据字典数据没有数据，不能导出"))
			return
		}
		SendBook(w, r, dictionarySheet, dictionarySheet, dictionaryColumns, rows)
	})
	RegisterImports(mux, s.Service, wrap, opts, ConfigPrefix+"/import", dictionaryColumns, saveDictionaryBook)
}

func saveDictionaryBook(tx *sql.Tx, r *http.Request, rows []wire.Object) (wire.Result, error) {
	if len(rows) == 0 {
		return wire.Bad("数据字典数据没有数据，不能导入"), nil
	}
	ctx := r.Context()
	if err := Lock(ctx, tx, "dictionary"); err != nil {
		return wire.Result{}, err
	}
	for _, row := range rows {
		for _, f := range []wire.PreparationField{{Column: "id", Key: "id"}, {Column: "pid", Key: "父id"}, {Column: "type", Key: "类型"}, {Column: "key", Key: "名称"}} {
			if strings.TrimSpace(wire.Str(row[f.Column])) == "" {
				return wire.Bad(f.Key + "不能为空"), nil
			}
		}
		id := wire.Str(row["id"])
		if reason, err := checkDictionaryParent(ctx, tx, id, wire.Str(row["pid"])); reason != "" || err != nil {
			return wire.Bad(reason), err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM config_dictionaries WHERE namespace='delivery' AND id=$1)", id).Scan(&exists); err != nil {
			return wire.Result{}, err
		}
		checkID := ""
		if exists {
			checkID = id
		}
		if reason, err := dictionaryDuplicate(ctx, tx, wire.Str(row["key"]), checkID); reason != "" || err != nil {
			return wire.Bad(reason), err
		}
		if err := putDictionary(ctx, tx, id, row, "", exists, true); err != nil {
			return wire.Result{}, err
		}
	}
	return wire.Success(nil), nil
}
