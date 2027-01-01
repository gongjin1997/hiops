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
	"strings"

	"github.com/xuri/excelize/v2"
)

// ErrWorkbook distinguishes a malformed file from validation errors returned
// by the importing module.
var ErrWorkbook = errors.New("工作簿无效")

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
	number := 0
	return book.each(worksheet, "worksheet", "sheetData", "row", func(d *xml.Decoder, s xml.StartElement) error {
		var row struct {
			Number int `xml:"r,attr"`
			Cells  []struct {
				Coord   string    `xml:"r,attr"`
				Type    string    `xml:"t,attr"`
				Value   string    `xml:"v"`
				Inline  textItem  `xml:"is"`
				Formula *struct{} `xml:"f"`
			} `xml:"c"`
		}
		if d.DecodeElement(&row, &s) != nil {
			return ErrWorkbook
		}
		if row.Number == 0 {
			row.Number = number + 1
		}
		if row.Number <= number || row.Number > excelize.TotalRows {
			return ErrWorkbook
		}
		number = row.Number
		values := make([]string, 0, len(row.Cells))
		last, formula := 0, 0
		for _, cell := range row.Cells {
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
			for len(values) < col-1 {
				values = append(values, "")
			}
			values = append(values, v)
		}
		return visit(number, values, formula)
	})
}

type workbook struct {
	ctx context.Context
	zip *zip.Reader
}

// Only open referenced XML parts. Skip drawings, media and other sheets
// without decompressing them. Read through EOF for ZIP CRC verification.
func (b workbook) each(name, root, section, tag string, handle func(*xml.Decoder, xml.StartElement) error) error {
	file, err := b.zip.Open(name)
	if err != nil {
		return ErrWorkbook
	}
	defer file.Close()
	input := bufio.NewReader(file)
	if bom, _ := input.Peek(3); string(bom) == "\uFEFF" {
		_, _ = input.Discard(3)
	}
	d := xml.NewDecoder(input)
	var seen, inRoot, inSection bool
	for {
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
				if err := d.Skip(); err != nil {
					return ErrWorkbook
				}
			}
		case xml.EndElement:
			if inSection {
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
