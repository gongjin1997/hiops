package legacydelivery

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
	"liveops/internal/legacymodel"
)

const preparationBookLimit = 16 << 20
const preparationBookUnzipLimit = 64 << 20
const dictionarySheet = "dataDictionary"

var dictionaryColumns = []column{
	{key: "id", title: "id", width: 22}, {key: "pid", title: "父id", width: 22},
	{key: "type", title: "类型", width: 16}, {key: "key", title: "名称", width: 28},
	{key: "value", title: "值", width: 32}, {key: "extValue1", title: "扩展值1", width: 22},
	{key: "extValue2", title: "扩展值2", width: 22}, {key: "extValue3", title: "扩展值3", width: 22},
	{key: "description", title: "描述", width: 28}, {key: "createdBy", title: "创建人", width: 16},
	{key: "createdTime", title: "创建时间", width: 22}, {key: "lastUpdatedBy", title: "修改人", width: 16},
	{key: "lastUpdatedTime", title: "修改时间", width: 22},
}

func makePreparationBook(sheet string, columns []column, records []object) (*bytes.Buffer, error) {
	f := excelize.NewFile()
	defer f.Close()
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		return nil, err
	}
	for i, c := range columns {
		letter, _ := excelize.ColumnNumberToName(i + 1)
		if err := f.SetColWidth(sheet, letter, letter, c.width); err != nil {
			return nil, err
		}
		if err := f.SetCellStr(sheet, letter+"1", c.title); err != nil {
			return nil, err
		}
	}
	dateStyle, err := f.NewStyle(&excelize.Style{CustomNumFmt: textRef("yyyy-mm-dd hh:mm:ss")})
	if err != nil {
		return nil, err
	}
	for row, data := range records {
		for i, c := range columns {
			v := data[c.key]
			if v == nil {
				continue
			}
			cell, _ := excelize.CoordinatesToCellName(i+1, row+2)
			if c.key == "createdTime" || c.key == "lastUpdatedTime" || c.key == "beginTime" || c.key == "endTime" {
				if when, parseErr := time.Parse("2006-01-02 15:04:05", str(v)); parseErr == nil {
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

func preparationBookRows(reader io.Reader, columns []column) ([]object, error) {
	return boundedPreparationBookRows(reader, columns, 5000)
}

func boundedPreparationBookRows(reader io.Reader, columns []column, rowLimit int) ([]object, error) {
	f, err := openPreparationBook(reader)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return preparationSheetRows(f, columns, rowLimit, nil)
}

func openPreparationBook(reader io.Reader) (*excelize.File, error) {
	return excelize.OpenReader(reader, excelize.Options{UnzipSizeLimit: preparationBookUnzipLimit, UnzipXMLSizeLimit: preparationBookLimit, RawCellValue: true})
}

func preparationSheetRows(f *excelize.File, columns []column, rowLimit int, inlineCells func(int, []string) ([]string, error)) ([]object, error) {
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
	var records []object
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
		item := object{}
		for i, c := range columns {
			if i >= len(cells) || cells[i] == "" {
				continue
			}
			value := cells[i]
			if c.key == "createdTime" || c.key == "lastUpdatedTime" || c.key == "beginTime" || c.key == "endTime" {
				if serial, err := strconv.ParseFloat(value, 64); err == nil {
					when, err := excelize.ExcelDateToTime(serial, false)
					if err != nil {
						return nil, err
					}
					value = when.Format("2006-01-02 15:04:05")
				}
			}
			item[c.key] = value
		}
		if len(item) > 0 {
			records = append(records, item)
		}
	}
	return records, rows.Error()
}

type preparationBookSave func(*sql.Tx, *http.Request, []object) (result, error)

type preparationBookSource interface {
	io.ReadSeeker
	io.ReaderAt
}

func (s service) registerPreparationImports(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options, path string, columns []column, save preparationBookSave) {
	s.registerPreparationBookImports(mux, wrap, opts, path, func(reader preparationBookSource) ([]object, error) {
		return preparationBookRows(reader, columns)
	}, save)
}

func (s service) registerPreparationBookImports(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options, path string, read func(preparationBookSource) ([]object, error), save preparationBookSave) {
	for _, mode := range []string{"file", "obs"} {
		mountExact(mux, wrap, "POST", path+"/"+mode, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, preparationBookLimit)
			var reader preparationBookSource
			if mode == "file" {
				f, _, err := r.FormFile("file")
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
				if err != nil {
					legacymodel.Write(w, r, systemError())
					return
				}
				defer f.Close()
				reader = f
			} else {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					legacymodel.Write(w, r, systemError())
					return
				}
				data, problem := legacymodel.ParseJSON(string(raw), '{')
				if problem != "" {
					legacymodel.Write(w, r, bad(problem+"  请检查参数中的JSON类型参数"))
					return
				}
				obj := asObject(data)
				key := str(obj["filePath"])
				if strings.TrimSpace(key) == "" {
					legacymodel.Write(w, r, bad("文件路径不能为空"))
					return
				}
				if strings.HasSuffix(key, "/") {
					legacymodel.Write(w, r, bad("文件路径不能以/结尾"))
					return
				}
				raw, err = opts.Storage.GetLimited(r.Context(), str(obj["bucketName"]), key, preparationBookLimit)
				if err != nil || len(raw) > preparationBookLimit {
					legacymodel.Write(w, r, systemError())
					return
				}
				reader = bytes.NewReader(raw)
			}
			records, err := read(reader)
			if err != nil {
				legacymodel.Write(w, r, systemError())
				return
			}
			writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) { return save(tx, r, records) })
		})
	}
}

func writePreparationTx(s service, w http.ResponseWriter, r *http.Request, f func(*sql.Tx) (result, error)) {
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		legacymodel.Write(w, r, dbError())
		return
	}
	defer tx.Rollback()
	out, err := f(tx)
	if err == nil && out.Code == "200" {
		err = tx.Commit()
	}
	if err != nil {
		out = dbError()
	}
	legacymodel.Write(w, r, out)
}

func sendPreparationBook(w http.ResponseWriter, r *http.Request, name, sheet string, columns []column, rows []object) {
	buf, err := makePreparationBook(sheet, columns, rows)
	if err != nil {
		legacymodel.Write(w, r, systemError())
		return
	}
	w.Header().Set("Content-Type", "application/vnd.ms-excel;charset=UTF-8")
	w.Header().Set("Content-Disposition", "attachment;filename="+name+".xlsx")
	if r.Method != "HEAD" {
		_, _ = w.Write(buf.Bytes())
	}
}

func (s service) registerDictionaryBooks(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	mountExact(mux, wrap, "GET", ConfigPrefix+"/export/all", func(w http.ResponseWriter, r *http.Request) {
		tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			legacymodel.Write(w, r, dbError())
			return
		}
		defer tx.Rollback()
		rows, err := prepRows(r.Context(), tx, dictionaryFields, dictionaryTable, " ORDER BY pid,key_name LIMIT 1000")
		if err != nil {
			legacymodel.Write(w, r, dbError())
			return
		}
		if len(rows) == 0 {
			legacymodel.Write(w, r, bad("导出数据字典出错：数据字典数据没有数据，不能导出"))
			return
		}
		sendPreparationBook(w, r, dictionarySheet, dictionarySheet, dictionaryColumns, rows)
	})
	s.registerPreparationImports(mux, wrap, opts, ConfigPrefix+"/import", dictionaryColumns, saveDictionaryBook)
}

func saveDictionaryBook(tx *sql.Tx, r *http.Request, rows []object) (result, error) {
	if len(rows) == 0 {
		return bad("数据字典数据没有数据，不能导入"), nil
	}
	ctx := r.Context()
	if err := lockPreparation(ctx, tx, "dictionary"); err != nil {
		return result{}, err
	}
	for _, row := range rows {
		for _, f := range []preparationField{{"id", "id"}, {"pid", "父id"}, {"type", "类型"}, {"key", "名称"}} {
			if strings.TrimSpace(str(row[f.column])) == "" {
				return bad(f.key + "不能为空"), nil
			}
		}
		id := str(row["id"])
		if reason, err := checkDictionaryParent(ctx, tx, id, str(row["pid"])); reason != "" || err != nil {
			return bad(reason), err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM legacy_deploy_config WHERE id=$1)", id).Scan(&exists); err != nil {
			return result{}, err
		}
		checkID := ""
		if exists {
			checkID = id
		}
		if reason, err := dictionaryDuplicate(ctx, tx, str(row["key"]), checkID); reason != "" || err != nil {
			return bad(reason), err
		}
		if err := putDictionary(ctx, tx, id, row, "", exists, true); err != nil {
			return result{}, err
		}
	}
	return success(nil), nil
}
