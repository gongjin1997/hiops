package preparation

import (
	"bytes"
	"database/sql"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

const sheetName = "serviceList"

func WriteBook(records []wire.Object) (*bytes.Buffer, error) {
	return writeBook(records)
}

func writeBook(records []wire.Object) (*bytes.Buffer, error) {
	return writeBookWithOptions(records, false)
}

func writeBookWithOptions(records []wire.Object, includeCert bool) (*bytes.Buffer, error) {
	f := excelize.NewFile()
	defer f.Close()
	if err := f.SetSheetName("Sheet1", sheetName); err != nil {
		return nil, err
	}
	cols := serviceCols
	if includeCert {
		cols = append(append([]wire.Column(nil), serviceCols...), certReplaceCol)
	}
	for col, c := range cols {
		letter, _ := excelize.ColumnNumberToName(col + 1)
		if err := f.SetColWidth(sheetName, letter, letter, c.Width); err != nil {
			return nil, err
		}
		if err := f.SetCellStr(sheetName, letter+"1", c.Title); err != nil {
			return nil, err
		}
	}
	if err := f.SetRowHeight(sheetName, 1, 20); err != nil {
		return nil, err
	}
	for i, row := range records {
		for j, c := range cols {
			cell, _ := excelize.CoordinatesToCellName(j+1, i+2)
			v := row[c.Key]
			if c.Key == "createdTime" || c.Key == "lastUpdatedTime" {
				if s, ok := v.(string); ok && s != "" {
					v, _ = time.ParseInLocation("2006-01-02 15:04:05", s, time.Local)
				}
			}
			if v != nil {
				if err := f.SetCellValue(sheetName, cell, v); err != nil {
					return nil, err
				}
			}
		}
		if err := f.SetRowHeight(sheetName, i+2, 15); err != nil {
			return nil, err
		}
	}
	return f.WriteToBuffer()
}

func ReadBook(reader io.Reader) ([]wire.Object, error) {
	return readBook(reader)
}

func readBook(reader io.Reader) ([]wire.Object, error) {
	f, err := excelize.OpenReader(reader)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tabs := f.GetSheetList()
	if len(tabs) == 0 {
		return nil, nil
	}
	rows, err := f.GetRows(tabs[0])
	if err != nil {
		return nil, err
	}
	certIdx := -1
	if len(rows) > 0 {
		for idx, h := range rows[0] {
			if strings.TrimSpace(h) == certReplaceCol.Title || strings.EqualFold(strings.TrimSpace(h), certReplaceCol.Key) {
				certIdx = idx
				break
			}
		}
		if certIdx < 0 && len(rows[0]) > len(serviceCols) {
			certIdx = len(serviceCols)
		}
	}
	records := []wire.Object{}
	for i, row := range rows {
		if i == 0 || len(row) == 0 {
			continue
		}
		item := wire.Object{}
		for j, c := range serviceCols[:14] {
			if j >= len(row) || row[j] == "" {
				continue
			}
			v := row[j]
			if j >= 7 && j < 13 {
				n, err := strconv.ParseFloat(v, 64)
				if err != nil {
					return nil, err
				}
				item[c.Key] = int64(n)
			} else {
				item[c.Key] = v
			}
		}
		if certIdx >= 0 && certIdx < len(row) && strings.TrimSpace(row[certIdx]) != "" {
			item[certReplaceCol.Key] = strings.TrimSpace(row[certIdx])
		}
		records = append(records, item)
	}
	return records, nil
}

func saveBook(tx *sql.Tx, r *http.Request, records []wire.Object) (wire.Result, error) {
	if len(records) == 0 {
		return wire.Bad("服务列表没有数据，不能导入"), nil
	}
	ctx := r.Context()
	if err := LockCatalog(ctx, tx); err != nil {
		return wire.Result{}, err
	}
	previous, err := serviceRows(ctx, tx, "", " LIMIT 1000", nil)
	if err != nil {
		return wire.Result{}, err
	}
	keys := map[string]string{}
	for _, row := range previous {
		keys[keyForService(row)] = wire.Str(row["id"])
	}
	for _, item := range records {
		for _, f := range []struct{ key, message string }{{"serviceName", "服务名称不能为空"}, {"serviceLevel", "服务层级不能为空"}, {"appId", "所属应用不能为空"}} {
			if strings.TrimSpace(wire.Str(item[f.key])) == "" {
				return wire.Bad(f.message), nil
			}
		}
		k := keyForService(item)
		id, exists := keys[k]
		if exists {
			delete(keys, k)
		} else {
			id, err = wire.NewID()
			if err != nil {
				return wire.SystemError(), nil
			}
		}
		if err = putService(ctx, tx, id, wire.Actor(r), item, exists); err != nil {
			return wire.Result{}, err
		}
	}
	for _, id := range keys {
		if _, err = tx.ExecContext(ctx, "DELETE FROM "+CatalogTable+" WHERE id=$1", id); err != nil {
			return wire.Result{}, err
		}
	}
	return wire.Success(nil), nil
}

func (s service) registerSheets(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts wire.Options) {
	wire.MountExact(mux, wrap, "GET", CatalogPrefix+"/export/all", func(w http.ResponseWriter, r *http.Request) {
		tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			wire.Write(w, r, wire.DBError())
			return
		}
		defer tx.Rollback()
		records, err := serviceRows(r.Context(), tx, "", " LIMIT 1000", nil)
		if err != nil {
			wire.Write(w, r, wire.DBError())
			return
		}
		if len(records) == 0 {
			wire.Write(w, r, wire.Bad("服务列表没有数据，不能导出"))
			return
		}
		buf, err := writeBookWithOptions(records, catalogCertReplaceEnabled(r.Context(), tx))
		if err != nil {
			wire.Write(w, r, wire.SystemError())
			return
		}
		w.Header().Set("Content-Type", "application/vnd.ms-excel;charset=UTF-8")
		w.Header().Set("Content-Disposition", "attachment;filename=serviceList.xlsx")
		if r.Method != "HEAD" {
			_, _ = w.Write(buf.Bytes())
		}
	})
	for _, mode := range []string{"file", httpx.LegacyStoreType} {
		wire.MountExact(mux, wrap, "POST", CatalogPrefix+"/import/"+mode, func(w http.ResponseWriter, r *http.Request) {
			var reader io.Reader
			if mode == "file" {
				f, _, err := r.FormFile("file")
				if err != nil {
					wire.Write(w, r, wire.SystemError())
					return
				}
				defer f.Close()
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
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
				raw, err = opts.Storage.Get(r.Context(), wire.Str(obj["bucketName"]), key)
				if err != nil {
					wire.Write(w, r, wire.SystemError())
					return
				}
				reader = bytes.NewReader(raw)
			}
			records, err := readBook(reader)
			if err != nil {
				wire.Write(w, r, wire.SystemError())
				return
			}
			tx, err := s.DB.BeginTx(r.Context(), nil)
			if err != nil {
				wire.Write(w, r, wire.DBError())
				return
			}
			defer tx.Rollback()
			res, err := saveBook(tx, r, records)
			if err == nil && res.Code == "200" {
				err = tx.Commit()
			}
			if err != nil {
				res = wire.DBError()
			}
			wire.Write(w, r, res)
		})
	}
}
