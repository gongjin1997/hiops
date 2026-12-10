package parameter

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/xuri/excelize/v2"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
)

func serviceParameterBookRows(source preparation.BookSource) ([]wire.Object, error) {
	book, err := preparation.OpenBook(source)
	if err != nil {
		return nil, err
	}
	defer book.Close()
	if len(book.GetSheetList()) == 0 {
		return nil, nil
	}
	part, err := openServiceParameterSheet(book, source)
	if err != nil {
		return nil, err
	}
	defer part.Close()
	decoder := xml.NewDecoder(io.LimitReader(part, preparation.BookUnzipLimit))
	decoder.CharsetReader = book.CharsetReader
	inline := serviceParameterInlineRows{decoder: decoder, cells: make([]string, len(parameterColumns))}
	return preparation.SheetRows(book, parameterColumns, 5000, inline.read)
}

// Use the actual first sheet relationship. Excelize keeps small parts in
// memory and can spill a large worksheet to disk. Stream the original ZIP
// part in that case, within the file limits enforced by preparation.OpenBook.
func openServiceParameterSheet(book *excelize.File, source preparation.BookSource) (io.ReadCloser, error) {
	workbook, err := serviceParameterRelationship(book, "_rels/.rels", "")
	if err != nil {
		return nil, err
	}
	workbook = strings.TrimPrefix(workbook, "/")
	rels := path.Join(path.Dir(workbook), "_rels", path.Base(workbook)+".rels")
	target, err := serviceParameterRelationship(book, rels, book.WorkBook.Sheets.Sheet[0].ID)
	if err != nil {
		return nil, err
	}
	target = strings.ReplaceAll(target, "\\", "/")
	if !strings.HasPrefix(target, "/") {
		target = path.Join(path.Dir(workbook), target)
	}
	part := strings.TrimPrefix(path.Clean(target), "/")
	if data, ok := book.Pkg.Load(part); ok {
		return io.NopCloser(bytes.NewReader(data.([]byte))), nil
	}
	size, err := source.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	archive, err := zip.NewReader(source, size)
	if err != nil {
		return nil, err
	}
	for i := len(archive.File) - 1; i >= 0; i-- {
		file := archive.File[i]
		if strings.ReplaceAll(file.Name, "\\", "/") == part {
			return file.Open()
		}
	}
	return nil, errors.New("service parameter worksheet part not found")
}

func serviceParameterRelationship(book *excelize.File, part, id string) (string, error) {
	if data, ok := book.Pkg.Load(part); ok {
		var rels struct {
			Items []struct {
				ID         string `xml:"Id,attr"`
				Type       string `xml:"Type,attr"`
				Target     string `xml:"Target,attr"`
				TargetMode string `xml:"TargetMode,attr"`
			} `xml:"Relationship"`
		}
		decoder := xml.NewDecoder(bytes.NewReader(data.([]byte)))
		decoder.CharsetReader = book.CharsetReader
		if err := decoder.Decode(&rels); err != nil {
			return "", err
		}
		for _, rel := range rels.Items {
			if rel.TargetMode == "External" {
				continue
			}
			workbook := id == "" && (rel.Type == excelize.SourceRelationshipOfficeDocument ||
				rel.Type == "http://purl.oclc.org/ooxml/officeDocument/relationships/officeDocument")
			if workbook || (id != "" && rel.ID == id) {
				return rel.Target, nil
			}
		}
	}
	return "", errors.New("service parameter workbook relationship not found")
}

// EasyExcel applies String.trim to the final workbook text. Its inline
// reader retains the literal _xHHHH_ spelling, while Excelize decodes it as
// for shared strings. Restore inline text only and keep the primary iterator
// for other cells and types. At most one row of inline text is retained.
type serviceParameterInlineRows struct {
	decoder *xml.Decoder
	cells   []string
	row     int
	done    bool
}

func (r *serviceParameterInlineRows) read(row int, cells []string) ([]string, error) {
	for r.row < row && !r.done {
		if err := r.next(); err != nil {
			return nil, err
		}
	}
	if r.row == row {
		for i, text := range r.cells {
			if text == "" {
				continue
			}
			if i >= len(cells) {
				cells = append(cells, make([]string, i+1-len(cells))...)
			}
			cells[i] = text
		}
	}
	for i := 0; i < min(len(cells), len(r.cells)); i++ {
		cells[i] = trimServiceParameterImport(cells[i])
	}
	return cells, nil
}

func (r *serviceParameterInlineRows) next() error {
	for {
		token, err := r.decoder.Token()
		if err == io.EOF {
			r.done = true
			return nil
		}
		if err != nil {
			return err
		}
		switch element := token.(type) {
		case xml.StartElement:
			if element.Name.Local == "row" {
				r.row++
				if index, _ := strconv.Atoi(parameterXMLAttribute(element, "r")); index != 0 {
					r.row = index
				}
				return r.readCells()
			}
		case xml.EndElement:
			if element.Name.Local == "sheetData" {
				r.done = true
				return nil
			}
		}
	}
}

func (r *serviceParameterInlineRows) readCells() error {
	clear(r.cells)
	col := 0
	for {
		token, err := r.decoder.Token()
		if err != nil {
			return err
		}
		switch element := token.(type) {
		case xml.StartElement:
			if element.Name.Local != "c" {
				continue
			}
			col++
			if ref := parameterXMLAttribute(element, "r"); ref != "" {
				col, _, err = excelize.CellNameToCoordinates(ref)
				if err != nil {
					return err
				}
			}
			if col > len(r.cells) || parameterXMLAttribute(element, "t") != "inlineStr" {
				if err := r.decoder.Skip(); err != nil {
					return err
				}
				continue
			}
			text, err := readInlineParameterText(r.decoder)
			if err != nil {
				return err
			}
			r.cells[col-1] = text
		case xml.EndElement:
			if element.Name.Local == "row" {
				return nil
			}
		}
	}
}

func readInlineParameterText(decoder *xml.Decoder) (string, error) {
	var text strings.Builder
	for {
		token, err := decoder.Token()
		if err != nil {
			return "", err
		}
		switch element := token.(type) {
		case xml.StartElement:
			if element.Name.Local == "t" {
				var run string
				if err := decoder.DecodeElement(&run, &element); err != nil {
					return "", err
				}
				text.WriteString(run)
			}
		case xml.EndElement:
			if element.Name.Local == "c" {
				return text.String(), nil
			}
		}
	}
}

func parameterXMLAttribute(element xml.StartElement, name string) string {
	for _, attr := range element.Attr {
		if attr.Name.Local == name {
			return attr.Value
		}
	}
	return ""
}
