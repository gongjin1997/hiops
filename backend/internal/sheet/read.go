package sheet

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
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

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"

	"hiops/internal/artifact"
	"hiops/internal/httpx"
)

const (
	// Clear 填在单元格里表示清空这一项。空着表示不改。
	Clear = "-"

	maxPreviewID = 128
)

// Upload 是上传的一份表格。
type Upload struct {
	Rows    []Row
	Ignored []string // 不认识的列，导入时没有看

	table     Table
	fileHash  [sha256.Size]byte
	hasFile   bool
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
	File      string `json:"file" label:"表格文件" format:"binary" required:"true" desc:".xlsx 或 .csv。不超过 64 MiB。只读第一个工作表，按表头认列，顺序不限"`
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
	httpx.StreamBody(w, r)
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
			return nil, problem("文件没有传完整，请重新选择")
		}
		if err = u.take(r.Context(), part); err != nil {
			return nil, err
		}
	}
	if !u.hasFile {
		return nil, problem("请选择要导入的表格")
	}
	return u, nil
}

func (u *Upload) take(ctx context.Context, part *multipart.Part) error {
	switch part.FormName() {
	case "file":
		if u.hasFile {
			return problem("一次只能导入一个文件")
		}
		u.hasFile = true
		file, err := Spool(part)
		if errors.Is(err, ErrTooLarge) {
			return problem(err.Error())
		}
		if err != nil {
			return problem("文件暂存失败，请检查磁盘空间或重新选择文件")
		}
		defer file.Close()
		if file.Size() == 0 {
			return problem("请选择要导入的表格")
		}
		u.fileHash = file.SHA256()
		return u.parse(ctx, file.SectionReader)
	case "previewId":
		data, err := io.ReadAll(io.LimitReader(part, maxPreviewID+1))
		if err != nil {
			return problem("文件没有传完整，请重新选择")
		}
		if len(data) > maxPreviewID || u.previewID != "" {
			return problem("预览编号无效，请重新预览")
		}
		u.previewID = string(data)
	default:
		return problem("请选择要导入的表格")
	}
	return nil
}

// Spool 把上传的表格存成临时文件。超出上限时不再往下收。
func Spool(src io.Reader) (*artifact.Snapshot, error) {
	file, err := artifact.Spool(io.LimitReader(src, maxFile+1))
	if err == nil && file.Size() > maxFile {
		_ = file.Close()
		return nil, ErrTooLarge
	}
	return file, err
}

// ParseForTest 读一份表格的内容，不经过 HTTP。
func (t Table) ParseForTest(file []byte) (*Upload, error) {
	u := &Upload{table: t, fileHash: sha256.Sum256(file)}
	return u, u.parse(context.Background(), io.NewSectionReader(bytes.NewReader(file), 0, int64(len(file))))
}

func (u *Upload) parse(ctx context.Context, src *io.SectionReader) error {
	var magic [4]byte
	_, err := src.ReadAt(magic[:], 0)
	if err != nil && err != io.EOF {
		return err
	}
	var columns []string
	row := func(number int, cells []string) error {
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
				row.Values[columns[i]] = strings.Clone(cell)
			}
		}
		if len(row.Values) > 0 {
			u.Rows = append(u.Rows, row)
		}
		return nil
	}
	switch string(magic[:]) {
	case "PK\x03\x04":
		err = ReadWorkbook(ctx, src, false, func(n int, cells []string, _ int) error { return row(n, cells) })
		if errors.Is(err, ErrWorkbook) {
			return problem("表格打不开，请用 Excel 或 WPS 重新保存为 .xlsx")
		}
		if errors.Is(err, ErrTooLarge) {
			return problem(err.Error())
		}
	case "\xD0\xCF\x11\xE0":
		return problem("这是旧版 .xls，或者加了密码的表格。请另存为 .xlsx 再导入")
	default:
		err = readCSV(ctx, src, row)
	}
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

// Validate the encoding in a streaming pass. The optional GB18030 decoder,
// CSV reader and preview digest all read the very same snapshot.
func readCSV(ctx context.Context, file *io.SectionReader, row func(int, []string) error) error {
	const bad = problem("只支持 .xlsx 和 .csv 表格")
	var bom [3]byte
	_, _ = file.ReadAt(bom[:], 0)
	start := int64(0)
	if string(bom[:]) == "\xEF\xBB\xBF" {
		start = 3
	}
	stream := func() io.Reader { return io.NewSectionReader(file, start, file.Size()-start) }
	valid := transform.NewReader(stream(), encoding.UTF8Validator)
	buf := make([]byte, 64<<10)
	gb := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := valid.Read(buf)
		if bytes.IndexByte(buf[:n], 0) >= 0 {
			return bad
		}
		if err == io.EOF {
			break
		}
		if errors.Is(err, encoding.ErrInvalidUTF8) {
			gb = true
			break
		}
		if err != nil {
			return err
		}
	}
	text := func() io.Reader {
		if gb {
			return simplifiedchinese.GB18030.NewDecoder().Reader(stream())
		}
		return stream()
	}
	// Validate the whole GB18030 stream before returning any header error.
	// A binary file can contain a newline before the first invalid byte.
	first := bufio.NewReader(text())
	tab, comma, header := false, false, true
	for i := 0; ; i++ {
		if i%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		c, _, err := first.ReadRune()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if c == 0 || gb && c == utf8.RuneError {
			return bad
		}
		if header {
			switch c {
			case '\t':
				tab = true
			case ',':
				comma = true
			case '\n':
				header = false
			}
		}
		if !header && !gb {
			break
		}
	}
	r := csv.NewReader(text())
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	if tab && !comma {
		r.Comma = '\t'
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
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
