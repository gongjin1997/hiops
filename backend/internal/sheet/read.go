package sheet

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/simplifiedchinese"

	"hiops/internal/httpx"
)

const (
	// Clear 填在单元格里表示清空这一项。空着表示不改。
	Clear = "-"

	maxFile      = 8 << 20
	maxUnzip     = 64 << 20
	maxPreviewID = 128
)

// Upload 是上传的一份表格。
type Upload struct {
	Rows    []Row
	Ignored []string // 不认识的列，导入时没有看

	table     Table
	file      []byte
	previewID string
}

// Row 是表格里的一行。
type Row struct {
	Number int // 在表格里的行号，从 1 数，表头也算
	Values Values
}

// Text 取一格的内容。空着时 written 为假，表示不改；填了减号时返回空串，表示清空。
func (r Row) Text(key string) (text string, written bool) {
	text = r.Values[key]
	if text == Clear {
		return "", true
	}
	return text, text != ""
}

// SheetImportRequest 是导入接口的请求。
type SheetImportRequest struct {
	File      string `json:"file" label:"表格文件" format:"binary" required:"true" desc:".xlsx 或 .csv，不超过 8 MiB。只读第一个工作表，按表头认列，顺序不限"`
	PreviewID string `json:"previewId,omitempty" label:"预览编号" desc:"不带时只预览，不写入；带上预览返回的编号时写入"`
}

// SheetExportRequest 是导出接口的请求：导出哪些记录。
type SheetExportRequest struct {
	IDs []string `json:"ids,omitempty" label:"记录编号" desc:"只导出这些记录，按这里的顺序；省略时导出全部。已经不存在的跳过"`
}

const maxSelection = 20000

// ReadSelection 仅省略 ids 时返回 nil，空数组只导出表头。
func ReadSelection(w http.ResponseWriter, r *http.Request) (ids []string, ok bool) {
	body, ok := httpx.ReadJSONObject(w, r, 2<<20, true)
	if !ok {
		return nil, false
	}
	raw, chosen := body.Value("ids")
	switch {
	case body.Has("ids") && (!chosen || json.Unmarshal(raw, &ids) != nil):
		body.Reject("ids", "记录编号须为字符串数组")
	case len(ids) > maxSelection:
		body.Reject("ids", fmt.Sprintf("一次最多导出 %d 条", maxSelection))
	default:
		for _, id := range ids {
			if strings.TrimSpace(id) == "" || strings.ContainsRune(id, 0) {
				body.Reject("ids", "请填写有效的记录编号")
				break
			}
		}
	}
	body.Only("ids")
	return ids, body.OK(w)
}

// Receive 读出上传的表格。返回 false 时响应已经写好。
func (t Table) Receive(w http.ResponseWriter, r *http.Request) (*Upload, bool) {
	u, err := t.receive(w, r)
	var bad problem
	switch {
	case errors.As(err, &bad):
		httpx.FailField(w, "file", string(bad))
	case err != nil:
		httpx.InternalError(w, err)
	}
	return u, err == nil
}

// problem 是文件本身的问题，文字直接给使用者看。别的错误是系统故障，不外露。
type problem string

func (p problem) Error() string { return string(p) }

func (t Table) receive(w http.ResponseWriter, r *http.Request) (*Upload, error) {
	tooBig := problem(fmt.Sprintf("文件超过 %d MiB，请拆成几份导入", maxFile>>20))
	r.Body = http.MaxBytesReader(w, r.Body, maxFile+(1<<20))
	form, err := r.MultipartReader()
	if err != nil {
		return nil, problem("请选择要导入的表格")
	}
	u := &Upload{table: t}
	for {
		part, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var large *http.MaxBytesError
			if errors.As(err, &large) {
				return nil, tooBig
			}
			return nil, problem("文件没有传完整，请重新选择")
		}
		if err = u.take(part); err != nil {
			return nil, err
		}
	}
	switch {
	case len(u.file) > maxFile:
		return nil, tooBig
	case len(u.file) == 0:
		return nil, problem("请选择要导入的表格")
	}
	return u, u.parse()
}

func (u *Upload) take(part *multipart.Part) error {
	defer part.Close()
	switch part.FormName() {
	case "file":
		if u.file != nil {
			return problem("一次只能导入一个文件")
		}
		data, err := io.ReadAll(io.LimitReader(part, maxFile+1))
		if err != nil {
			return problem("文件没有传完整，请重新选择")
		}
		u.file = data
	case "previewId":
		data, err := io.ReadAll(io.LimitReader(part, maxPreviewID))
		if err != nil {
			return problem("文件没有传完整，请重新选择")
		}
		u.previewID = string(data)
	}
	return nil
}

// ParseForTest 读一份表格的内容，不经过 HTTP。
func (t Table) ParseForTest(file []byte) (*Upload, error) {
	u := &Upload{table: t, file: file}
	return u, u.parse()
}

func (u *Upload) parse() error {
	read := readCSV
	switch {
	case bytes.HasPrefix(u.file, []byte("PK\x03\x04")):
		read = readXLSX
	case bytes.HasPrefix(u.file, []byte("\xD0\xCF\x11\xE0")):
		return problem("这是旧版 .xls，或者加了密码的表格。请另存为 .xlsx 再导入")
	}
	var columns []string // 每一列对应的字段名，不认识的是空串
	err := read(u.file, func(number int, cells []string) error {
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if !slices.ContainsFunc(cells, func(cell string) bool { return cell != "" }) {
			return nil
		}
		if columns == nil {
			var err error
			columns, err = u.header(cells)
			return err
		}
		if len(u.Rows) >= u.table.Limit {
			return problem(fmt.Sprintf("一次最多导入 %d 行，请拆成几份", u.table.Limit))
		}
		row := Row{Number: number, Values: Values{}}
		for i, cell := range cells {
			if i < len(columns) && columns[i] != "" && cell != "" {
				row.Values[columns[i]] = cell
			}
		}
		if len(row.Values) > 0 {
			u.Rows = append(u.Rows, row)
		}
		return nil
	})
	if err == nil && len(u.Rows) == 0 {
		err = problem("表格里没有要导入的数据")
	}
	return err
}

// header 按表头认列。列的顺序不限，多出来的列不影响，只是告诉使用者没有看。
func (u *Upload) header(cells []string) ([]string, error) {
	columns, seen := make([]string, len(cells)), map[string]bool{}
	for i, cell := range cells {
		if cell == "" {
			continue
		}
		found := slices.IndexFunc(u.table.Columns, func(c Column) bool { return c.Title == cell })
		switch {
		case found < 0:
			u.Ignored = append(u.Ignored, cell)
		case seen[cell]:
			return nil, problem(fmt.Sprintf("表头里有两列“%s”，请删掉一列", cell))
		case !u.table.Columns[found].View:
			columns[i] = u.table.Columns[found].Key
		}
		seen[cell] = true
	}
	var missing []string
	for _, c := range u.table.Columns {
		if c.Must && !seen[c.Title] {
			missing = append(missing, "“"+c.Title+"”")
		}
	}
	if len(missing) > 0 {
		return nil, problem(fmt.Sprintf("第一行要是表头，没有找到%s列。请下载模板，按模板的表头填写", strings.Join(missing, "、")))
	}
	return columns, nil
}

func readXLSX(file []byte, row func(int, []string) error) error {
	broken := problem("表格打不开，文件可能损坏或太大。请用 Excel 或 WPS 重新保存为 .xlsx")
	f, err := excelize.OpenReader(bytes.NewReader(file), excelize.Options{UnzipSizeLimit: maxUnzip, UnzipXMLSizeLimit: maxUnzip, RawCellValue: true})
	if err != nil {
		return broken
	}
	defer f.Close()
	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return broken
	}
	rows, err := f.Rows(sheets[0])
	if err != nil {
		return broken
	}
	defer rows.Close()
	for number := 1; rows.Next(); number++ {
		cells, err := rows.Columns()
		if err != nil {
			return broken
		}
		if err = row(number, cells); err != nil {
			return err
		}
	}
	if rows.Error() != nil {
		return broken
	}
	return nil
}

// readCSV 读逗号或制表符分隔的文本。中文 Windows 上的 Excel 另存 csv 用的是 GB18030，也认。
func readCSV(file []byte, row func(int, []string) error) error {
	text := bytes.TrimPrefix(file, []byte("\xEF\xBB\xBF"))
	if !utf8.Valid(text) {
		decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(text)
		if err != nil || bytes.ContainsRune(decoded, utf8.RuneError) {
			return problem("只支持 .xlsx 和 .csv 表格")
		}
		text = decoded
	}
	if bytes.IndexByte(text, 0) >= 0 {
		return problem("只支持 .xlsx 和 .csv 表格")
	}
	r := csv.NewReader(bytes.NewReader(text))
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	first, _, _ := bytes.Cut(text, []byte("\n"))
	if bytes.ContainsRune(first, '\t') && !bytes.ContainsRune(first, ',') {
		r.Comma = '\t'
	}
	for {
		cells, err := r.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return problem("csv 格式有误，请检查引号是否成对")
		}
		number, _ := r.FieldPos(0)
		if err = row(number, cells); err != nil {
			return err
		}
	}
}
