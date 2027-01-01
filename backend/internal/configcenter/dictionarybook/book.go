// Package dictionarybook handles the native, single-namespace dictionary workbook.
package dictionarybook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/artifact"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/sheet"

	"github.com/xuri/excelize/v2"
)

var headers = []string{"空间", "编码", "名称", "父编码", "类型", "内容", "排序", "描述", "扩展字段1", "扩展字段2", "扩展字段3", "扩展字段4", "备注", "是否加密"}
var fields = []string{"namespace", "code", "name", "parentCode", "type", "value", "orderNum", "description", "extValue1", "extValue2", "extValue3", "extValue4", "remark", "encrypted"}

type Row struct {
	Number                                      int
	Namespace, Code, Name, Parent, Type, Value  string
	Order                                       *int
	Description, Ext1, Ext2, Ext3, Ext4, Remark string
	Encrypted                                   bool
}

func Protected(kind string, values ...string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "pwd", "password", "encrypted", "secret":
		return true
	}
	for _, v := range values {
		if strings.Contains(v, keyring.AESValuePrefix) || strings.Contains(v, keyring.SM4ValuePrefix) {
			return true
		}
	}
	return false
}

func Build(rows []Row) ([]byte, error) {
	f := excelize.NewFile()
	defer f.Close()
	name := f.GetSheetName(0)
	put := func(n int, cells []string) error {
		for j, v := range cells {
			if !sheet.FitsCell(v) {
				return field(n, fields[j], "内容超过工作表单元格长度上限")
			}
			cell, err := excelize.CoordinatesToCellName(j+1, n)
			if err != nil {
				return err
			}
			if err = f.SetCellStr(name, cell, v); err != nil {
				return err
			}
		}
		return nil
	}
	if err := put(1, headers); err != nil {
		return nil, err
	}
	for i, x := range rows {
		order := ""
		if x.Order != nil {
			order = strconv.Itoa(*x.Order)
		}
		cells := []string{x.Namespace, x.Code, x.Name, x.Parent, x.Type, x.Value, order, x.Description, x.Ext1, x.Ext2, x.Ext3, x.Ext4, x.Remark, "否"}
		if x.Encrypted || Protected(x.Type, cells...) {
			for _, j := range []int{5, 7, 8, 9, 10, 11, 12} {
				cells[j] = ""
			}
			cells[13] = "是"
			if Protected("", cells...) {
				return nil, field(i+2, "code", "标识含受保护内容，无法导出")
			}
		}
		if err := put(i+2, cells); err != nil {
			return nil, err
		}
	}
	endCell, err := excelize.CoordinatesToCellName(len(headers), len(rows)+1)
	if err != nil {
		return nil, err
	}
	if err := f.SetSheetDimension(name, "A1:"+endCell); err != nil {
		return nil, err
	}
	b, err := f.WriteToBuffer()
	if err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func field(n int, k, msg string) error {
	var fe httpx.FieldErrors
	if n > 0 {
		k = fmt.Sprintf("rows[%d].%s", n, k)
	}
	fe.Add(k, msg)
	return fe.Err()
}

func Upload(w http.ResponseWriter, r *http.Request, ns string) ([]Row, error) {
	httpx.StreamBody(w, r)
	form, err := r.MultipartReader()
	if err != nil {
		return nil, field(0, "file", "请选择一个 xlsx 文件")
	}
	part, err := form.NextPart()
	if err != nil || part.FormName() != "file" || !strings.HasSuffix(strings.ToLower(part.FileName()), ".xlsx") {
		return nil, field(0, "file", "请选择一个 xlsx 文件")
	}
	data, err := artifact.Spool(part)
	if err != nil {
		return nil, field(0, "file", "工作簿暂存失败，请检查磁盘空间或重新选择文件")
	}
	defer data.Close()
	if _, err = form.NextPart(); err != io.EOF {
		return nil, field(0, "file", "每次导入一个工作簿")
	}
	return parse(r.Context(), data.Section(), ns)
}

func Parse(data []byte, ns string) ([]Row, error) {
	return parse(context.Background(), io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data))), ns)
}

func parse(ctx context.Context, file *io.SectionReader, ns string) ([]Row, error) {
	var result []Row
	seen := map[string]int{}
	header := false
	err := sheet.ReadWorkbook(ctx, file, true, func(n int, v []string, formula int) error {
		if n > 5001 {
			return field(n, "code", "每次最多导入 5000 条字典项")
		}
		if !header && n != 1 {
			return field(1, "code", "表头与导出模板不一致")
		}
		if len(v) > len(headers) {
			return field(n, "code", "存在未定义的列")
		}
		if formula > 0 {
			return field(n, fields[formula-1], "请填写文本，不支持公式")
		}
		if n == 1 {
			header = true
			if !slices.Equal(v, headers) {
				return field(1, "code", "表头与导出模板不一致")
			}
			return nil
		}
		if len(v) == 0 {
			return nil
		}
		v = append(v, make([]string, len(headers)-len(v))...)
		r := Row{Number: n, Namespace: strings.TrimSpace(v[0]), Code: strings.TrimSpace(v[1]), Name: strings.TrimSpace(v[2]), Parent: strings.TrimSpace(v[3]), Type: strings.TrimSpace(v[4]), Value: v[5], Description: v[7], Ext1: v[8], Ext2: v[9], Ext3: v[10], Ext4: v[11], Remark: v[12]}
		if r.Namespace != ns {
			return field(n, "namespace", "空间与当前选择不符")
		}
		if r.Code == "" || r.Code == "0" || utf8.RuneCountInString(r.Code) > 512 {
			return field(n, "code", "字典编码无效")
		}
		if r.Name == "" {
			r.Name = r.Code
		}
		if utf8.RuneCountInString(r.Name) > 255 {
			return field(n, "name", "名称超过 255 个字符")
		}
		if prev := seen[r.Code]; prev != 0 {
			return field(n, "code", fmt.Sprintf("与第 %d 行编码重复", prev))
		}
		seen[r.Code] = n
		if r.Parent == "" {
			r.Parent = "0"
		}
		if r.Parent == r.Code {
			return field(n, "parentCode", "不能将自身设为父项")
		}
		if v[13] != "" && v[13] != "否" || Protected(r.Type, v...) {
			return field(n, "encrypted", "请移除加密行，工作簿不导入受保护的值")
		}
		if v[6] != "" {
			order, err := strconv.ParseInt(strings.TrimSpace(v[6]), 10, 32)
			if err != nil {
				return field(n, "orderNum", "排序必须为整数")
			}
			i := int(order)
			r.Order = &i
		}
		result = append(result, r)
		return nil
	})
	if errors.Is(err, sheet.ErrWorkbook) {
		return nil, field(0, "file", "工作簿无效，请使用导出表头和单个工作表")
	}
	if err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, field(0, "file", "请检查工作表，至少需要一条字典项")
	}
	return result, nil
}
