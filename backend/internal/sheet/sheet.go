// Package sheet 是导入导出的底座：按同一份列定义写出表格、生成模板、把上传的表格读回来，
// 再用“先预览、后提交”的办法写进库。业务只管一行数据对应什么、怎么保存。
package sheet

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
)

// MediaType 是 xlsx 的媒体类型。
const MediaType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

const (
	helpSheet     = "填写说明"
	optionSheet   = "可选值"
	templateRows  = 2000 // 模板里带下拉的行数
	truncatedMark = "…（内容太长，已截断）"
)

// Column 是表格的一列。
type Column struct {
	Key     string   // 字段名，和接口里的一致，校验报错按它找到列
	Title   string   // 表头
	Width   float64  // 列宽，不写按 18
	Must    bool     // 新增时必须填
	Note    string   // 填写说明，写在表格的“填写说明”页
	Options []string // 可选值，表格里做成下拉
	View    bool     // 只供查看：导出里有，模板里没有，导入时不看
}

// Table 是一类记录的表格。
type Table struct {
	Name    string // 工作表名，也用在文件名里
	Columns []Column
	Limit   int // 一次最多导入几行
}

// Values 是一行的内容，用列的 Key 取。
type Values map[string]string

// Template 是只有表头、下拉和填写说明的空表。
func (t Table) Template() ([]byte, error) {
	blank := Table{Name: t.Name}
	for _, c := range t.Columns {
		if !c.View {
			blank.Columns = append(blank.Columns, c)
		}
	}
	return blank.Export(nil)
}

// Export 把记录写成 xlsx。导出的文件改完可以直接再导入。
func (t Table) Export(rows []Values) ([]byte, error) {
	columns := t.Columns
	f := excelize.NewFile()
	defer f.Close()
	if err := f.SetSheetName("Sheet1", t.Name); err != nil {
		return nil, err
	}
	styles, err := newStyles(f)
	if err != nil {
		return nil, err
	}
	// 先建说明页和可选值页：正文用流式写，写的过程中不能再动别的工作表。
	if err = writeHelp(f, styles, columns); err != nil {
		return nil, err
	}
	validations, err := writeOptions(f, columns, max(templateRows, len(rows)))
	if err != nil {
		return nil, err
	}
	for _, validation := range validations {
		if err = f.AddDataValidation(t.Name, validation); err != nil {
			return nil, err
		}
	}
	out, err := f.NewStreamWriter(t.Name)
	if err != nil {
		return nil, err
	}
	for i, c := range columns {
		if err = out.SetColWidth(i+1, i+1, cmp.Or(c.Width, 18)); err != nil {
			return nil, err
		}
	}
	if err = out.SetPanes(&excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"}); err != nil {
		return nil, err
	}
	header := make([]any, len(columns))
	for i, c := range columns {
		style := styles.header
		switch {
		case c.View:
			style = styles.view
		case c.Must:
			style = styles.must
		}
		header[i] = excelize.Cell{StyleID: style, Value: c.Title}
	}
	if err = out.SetRow("A1", header, excelize.RowOpts{Height: 22}); err != nil {
		return nil, err
	}
	for n, row := range rows {
		cells := make([]any, len(columns))
		for i, c := range columns {
			// 一律写成文本：编号前面的 0、长数字和看着像公式的内容都不会被改写。
			cells[i] = excelize.Cell{StyleID: styles.text, Value: clip(row[c.Key])}
		}
		if err = out.SetRow("A"+strconv.Itoa(n+2), cells); err != nil {
			return nil, err
		}
	}
	if err = out.Flush(); err != nil {
		return nil, err
	}
	f.SetActiveSheet(0)
	buffer, err := f.WriteToBuffer()
	if err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// Pick 挑出要导出的记录并换成表格的行。ids 为 nil 时全部导出，否则按 ids 的顺序，已经不在的跳过。
func Pick[T any](items []T, ids []string, id func(T) string, cells func(T) Values) []Values {
	rows := []Values{}
	if ids == nil {
		for _, item := range items {
			rows = append(rows, cells(item))
		}
		return rows
	}
	index := make(map[string]T, len(items))
	for _, item := range items {
		index[id(item)] = item
	}
	for _, ref := range ids {
		if item, ok := index[ref]; ok {
			rows = append(rows, cells(item))
		}
	}
	return rows
}

// Excel 按 UTF-16 码元计数，截断时不能拆开代理对。
func cellPrefix(text string, limit int) string {
	if len(text) > limit {
		for i, r := range text {
			limit -= utf16.RuneLen(r)
			if limit < 0 {
				return text[:i]
			}
		}
	}
	return text
}

// FitsCell 检查原文是否能完整写入一个单元格。
func FitsCell(text string) bool {
	return len(cellPrefix(text, excelize.TotalCellChars)) == len(text)
}

func clip(text string) string {
	if FitsCell(text) {
		return text
	}
	return cellPrefix(text, excelize.TotalCellChars-utf8.RuneCountInString(truncatedMark)) + truncatedMark
}

type styles struct{ header, must, view, text int }

func newStyles(f *excelize.File) (s styles, err error) {
	header := func(fill, color string) (int, error) {
		return f.NewStyle(&excelize.Style{
			Font:      &excelize.Font{Bold: true, Color: color},
			Fill:      excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{fill}},
			Alignment: &excelize.Alignment{Vertical: "center"},
			Border:    []excelize.Border{{Type: "bottom", Style: 1, Color: "C9CED8"}},
		})
	}
	if s.header, err = header("E8EEFB", "1F2937"); err != nil {
		return s, err
	}
	if s.must, err = header("CFDDFB", "1E3A8A"); err != nil {
		return s, err
	}
	if s.view, err = header("F1F2F4", "6B7280"); err != nil {
		return s, err
	}
	s.text, err = f.NewStyle(&excelize.Style{NumFmt: 49})
	return s, err
}

func writeHelp(f *excelize.File, s styles, columns []Column) error {
	if _, err := f.NewSheet(helpSheet); err != nil {
		return err
	}
	rows := [][]any{{"列", "新增时", "说明"}}
	for _, c := range columns {
		need, note := "可以不填", c.Note
		switch {
		case c.View:
			need, note = "不用填", strings.TrimSpace("只供查看，导入时不看这一列。"+note)
		case c.Must:
			need = "必填"
		}
		if len(c.Options) > 0 && len(c.Options) <= 8 {
			note += "可选：" + strings.Join(c.Options, "、") + "。"
		}
		rows = append(rows, []any{c.Title, need, note})
	}
	rows = append(rows, []any{}, []any{"改已有的记录", "", "单元格空着表示这一项不改；要清空，填一个减号 " + Clear + "。"},
		[]any{"导入", "", "先预览会新增、修改哪些，确认后才写入。有一行填错，整份都不会导入。"})
	for i, row := range rows {
		if err := f.SetSheetRow(helpSheet, "A"+strconv.Itoa(i+1), &row); err != nil {
			return err
		}
	}
	if err := f.SetCellStyle(helpSheet, "A1", "C1", s.header); err != nil {
		return err
	}
	for column, width := range map[string]float64{"A": 18, "B": 12, "C": 90} {
		if err := f.SetColWidth(helpSheet, column, column, width); err != nil {
			return err
		}
	}
	return nil
}

// writeOptions 把可选值放进单独一页并做成下拉。直接写在下拉里有 255 个字的上限。
func writeOptions(f *excelize.File, columns []Column, rows int) ([]*excelize.DataValidation, error) {
	var out []*excelize.DataValidation
	for i, c := range columns {
		if len(c.Options) == 0 || c.View {
			continue
		}
		if len(out) == 0 {
			if _, err := f.NewSheet(optionSheet); err != nil {
				return nil, err
			}
		}
		from, err := excelize.ColumnNumberToName(len(out) + 1)
		if err != nil {
			return nil, err
		}
		list := append([]string{c.Title}, c.Options...)
		if err = f.SetSheetCol(optionSheet, from+"1", &list); err != nil {
			return nil, err
		}
		column, err := excelize.ColumnNumberToName(i + 1)
		if err != nil {
			return nil, err
		}
		validation := excelize.NewDataValidation(true)
		validation.Sqref = fmt.Sprintf("%s2:%s%d", column, column, rows+1)
		validation.SetSqrefDropList(fmt.Sprintf("'%s'!$%s$2:$%s$%d", optionSheet, from, from, len(list)))
		// 只提示不拦：下拉里没有的写法，导入时按同一套规则判断。
		validation.ShowErrorMessage = false
		out = append(out, validation)
	}
	return out, nil
}

// Send 把表格作为附件发给浏览器，文件名带上日期。
func (t Table) Send(w http.ResponseWriter, suffix string, book []byte) {
	name := t.Name + suffix + "-" + time.Now().Format("20060102-1504") + ".xlsx"
	w.Header().Set("Content-Type", MediaType)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="export.xlsx"; filename*=UTF-8''`+url.PathEscape(name))
	_, _ = w.Write(book)
}
