package sheet

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/xuri/excelize/v2"
)

// ErrWorkbook distinguishes a malformed file from validation errors returned
// by the importing module.
var ErrWorkbook = errors.New("工作簿无效")

// ErrTooLarge 是文件或展开后的内容超出上限。
var ErrTooLarge = errors.New("表格太大，文件和单元格内容各不能超过 64 MiB，请拆成几份")

// 压缩和共享字符串都能让很小的文件展开成很大的内容，所以每一层各有上限。
const (
	maxFile = 64 << 20  // 上传的文件
	maxText = 64 << 20  // 读出的单元格文字合计
	maxPart = 128 << 20 // 工作簿里的一个部件解压后
	maxItem = 4 << 20   // 一行，或一条共享字符串的 XML
)

// ReadWorkbook streams the first worksheet in workbook order, resolving its
// actual package relationship (not the ZIP entry order or cached dimension).
// A positive formula column lets strict importers report the precise field.
func ReadWorkbook(ctx context.Context, source *io.SectionReader, single bool, visit func(number int, cells []string, formula int) error) error {
	z, err := zip.NewReader(source, source.Size())
	if err != nil {
		return ErrWorkbook
	}
	book := workbook{ctx, z}
	var id string
	if err = book.each("xl/workbook.xml", "workbook", "sheets", "sheet", func(d *xml.Decoder, s xml.StartElement) error {
		var item struct {
			ID string `xml:"id,attr"`
		}
		if d.DecodeElement(&item, &s) != nil || item.ID == "" || id != "" && single {
			return ErrWorkbook
		}
		if id == "" {
			id = item.ID
		}
		return nil
	}); err != nil {
		return err
	}
	if id == "" {
		return ErrWorkbook
	}
	var worksheet, shared string
	if err = book.each("xl/_rels/workbook.xml.rels", "Relationships", "", "Relationship", func(d *xml.Decoder, s xml.StartElement) error {
		var rel struct {
			ID     string `xml:"Id,attr"`
			Type   string `xml:"Type,attr"`
			Target string `xml:"Target,attr"`
			Mode   string `xml:"TargetMode,attr"`
		}
		if d.DecodeElement(&rel, &s) != nil {
			return ErrWorkbook
		}
		var dest *string
		switch {
		case rel.ID == id:
			if path.Base(rel.Type) != "worksheet" {
				return ErrWorkbook
			}
			dest = &worksheet
		case path.Base(rel.Type) == "sharedStrings":
			dest = &shared
		default:
			return nil
		}
		if *dest != "" || rel.Target == "" || rel.Mode != "" && rel.Mode != "Internal" {
			return ErrWorkbook
		}
		name := path.Join("xl", rel.Target)
		if strings.HasPrefix(rel.Target, "/") {
			name = strings.TrimPrefix(rel.Target, "/")
		}
		if !fs.ValidPath(name) {
			return ErrWorkbook
		}
		*dest = name
		return nil
	}); err != nil {
		return err
	}
	if worksheet == "" {
		return ErrWorkbook
	}
	var stringsTable sharedStrings
	if shared != "" {
		defer stringsTable.close()
		if err = stringsTable.read(book, shared); err != nil {
			return err
		}
	}
	number, total := 0, 0
	return book.each(worksheet, "worksheet", "sheetData", "row", func(d *xml.Decoder, s xml.StartElement) error {
		next := number + 1
		for _, a := range s.Attr {
			if a.Name.Local == "r" {
				var err error
				if next, err = strconv.Atoi(a.Value); err != nil {
					return ErrWorkbook
				}
			}
		}
		if next <= number || next > excelize.TotalRows {
			return ErrWorkbook
		}
		number = next
		var values []string
		last, formula := 0, 0
		// 逐格读取。整行一次解码时，几个字节的空单元格会占用上百字节内存。
		for {
			token, err := d.Token()
			if err != nil {
				return ErrWorkbook
			}
			if _, end := token.(xml.EndElement); end {
				break
			}
			start, ok := token.(xml.StartElement)
			if !ok {
				continue
			}
			if start.Name.Local != "c" {
				if d.Skip() != nil {
					return ErrWorkbook
				}
				continue
			}
			var cell struct {
				Coord   string    `xml:"r,attr"`
				Type    string    `xml:"t,attr"`
				Value   string    `xml:"v"`
				Inline  textItem  `xml:"is"`
				Formula *struct{} `xml:"f"`
			}
			if d.DecodeElement(&cell, &start) != nil {
				return ErrWorkbook
			}
			col, n := last+1, number
			if cell.Coord != "" {
				var err error
				col, n, err = excelize.CellNameToCoordinates(cell.Coord)
				if err != nil {
					return ErrWorkbook
				}
			}
			if col <= last || col > excelize.MaxColumns || n != number {
				return ErrWorkbook
			}
			last = col
			if cell.Formula != nil && formula == 0 {
				formula = col
			}
			v := cell.Value
			switch cell.Type {
			case "s":
				if v != "" {
					var e error
					v, e = stringsTable.get(v)
					if e != nil {
						return e
					}
				}
			case "inlineStr":
				v = cell.Inline.text()
			case "str":
				v = decodeEscapes(v)
			}
			if v == "" && cell.Formula == nil {
				continue
			}
			if !FitsCell(v) || strings.IndexByte(v, 0) >= 0 {
				return ErrWorkbook
			}
			if total += len(v); total > maxText {
				return ErrTooLarge
			}
			for len(values) < col-1 {
				values = append(values, "")
			}
			values = append(values, v)
		}
		return visit(number, values, formula)
	})
}

// 跳过的内容最多嵌套这么多层，解码器要为每层留一份记录。
const maxDepth = 256

type workbook struct {
	ctx context.Context
	zip *zip.Reader
}

// part 限制一个部件解压出的总量，以及当前这一项的大小。
type part struct {
	src         io.Reader
	total, item int64
	over        bool
}

func (p *part) Read(b []byte) (int, error) {
	n := min(p.total, p.item)
	if n <= 0 {
		p.over = true
		return 0, ErrTooLarge
	}
	got, err := p.src.Read(b[:min(int64(len(b)), n)])
	p.total -= int64(got)
	p.item -= int64(got)
	return got, err
}

// Only open referenced XML parts. Skip drawings, media and other sheets
// without decompressing them. Read through EOF for ZIP CRC verification.
func (b workbook) each(name, root, section, tag string, handle func(*xml.Decoder, xml.StartElement) error) (err error) {
	file, err := b.zip.Open(name)
	if err != nil {
		return ErrWorkbook
	}
	defer file.Close()
	src := &part{src: file, total: maxPart, item: maxItem}
	defer func() {
		if src.over {
			err = ErrTooLarge
		}
	}()
	input := bufio.NewReader(src)
	if bom, _ := input.Peek(3); string(bom) == "\uFEFF" {
		_, _ = input.Discard(3)
	}
	d := xml.NewDecoder(input)
	var seen, inRoot, inSection bool
	skipped := 0
	for {
		src.item = maxItem
		if err = b.ctx.Err(); err != nil {
			return err
		}
		token, err := d.Token()
		if err == io.EOF && seen && !inRoot {
			return nil
		}
		if err != nil {
			return ErrWorkbook
		}
		switch t := token.(type) {
		case xml.StartElement:
			if skipped > 0 {
				if skipped++; skipped > maxDepth {
					return ErrWorkbook
				}
				continue
			}
			switch {
			case !inRoot:
				if seen || t.Name.Local != root {
					return ErrWorkbook
				}
				seen, inRoot = true, true
			case !inSection && section != "" && t.Name.Local == section:
				inSection = true
			case (inSection || section == "") && t.Name.Local == tag:
				if err := handle(d, t); err != nil {
					return err
				}
			default:
				skipped = 1
			}
		case xml.EndElement:
			if skipped > 0 {
				skipped--
			} else if inSection {
				inSection = false
			} else {
				inRoot = false
			}
		case xml.CharData:
			if !inRoot && strings.TrimSpace(string(t)) != "" {
				return ErrWorkbook
			}
		}
	}
}
