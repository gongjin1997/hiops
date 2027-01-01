package sheet

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"hiops/internal/httpx"
)

// 一行会带来的变化。
const (
	Create = "create"
	Update = "update"
	Same   = "same"
	Failed = "error"
)

// SheetImportResult 是一次导入的结果。预览和写入返回同样的内容。
type SheetImportResult struct {
	Applied   bool              `json:"applied" label:"是否已写入" desc:"false 表示这是预览，数据没有变"`
	PreviewID string            `json:"previewId" label:"预览编号" desc:"写入时原样带回；有行出错时为空"`
	Created   int               `json:"created" label:"新增行数" desc:"会新增的记录数"`
	Updated   int               `json:"updated" label:"修改行数" desc:"会修改的记录数"`
	Unchanged int               `json:"unchanged" label:"没有变化的行数" desc:"和现在一样、不用写入的行数"`
	Failed    int               `json:"failed" label:"出错行数" desc:"大于 0 时整份都不会写入"`
	Ignored   []string          `json:"ignoredColumns" label:"没有读取的列" desc:"表头不认识、导入时没有看的列"`
	Rows      []SheetImportLine `json:"rows" label:"每一行的结果" desc:"按表格里的顺序"`
}

// SheetImportLine 是一行的结果。
type SheetImportLine struct {
	Number   int                  `json:"row" label:"行号" desc:"在表格里的行号，表头是第 1 行"`
	Name     string               `json:"name" label:"对象名称" desc:"这一行对应的记录叫什么"`
	Action   string               `json:"action" label:"会做什么" enum:"create,update,same,error" desc:"create 新增，update 修改，same 没有变化，error 有要改的地方"`
	Changes  []SheetImportChange  `json:"changes" label:"变化的内容" desc:"新增时是写入的全部内容"`
	Problems []SheetImportProblem `json:"problems" label:"要改的地方" desc:"出错的行才有"`
}

// SheetImportChange 是一格的变化。
type SheetImportChange struct {
	Column string `json:"column" label:"列名" desc:"表头上的名称"`
	From   string `json:"from" label:"原来的内容" desc:"新增时为空"`
	To     string `json:"to" label:"写入后的内容" desc:"清空时为空"`
}

// SheetImportProblem 是一处要改的地方。
type SheetImportProblem struct {
	Column  string `json:"column" label:"列名" desc:"说不清是哪一列时为空"`
	Message string `json:"message" label:"原因" desc:"要怎么改"`
}

// Outcome 是业务处理完一行之后的样子。新增时 Before 为 nil。
type Outcome struct {
	Name          string
	Before, After Values
	// References 记录预览中只显示名称的实际对象。新增记录的随机编号不参与比较。
	References []string
}

// ErrPreview 表示这次只是预览：调用方要回滚事务，结果照常返回。
var ErrPreview = errors.New("只预览，不写入")

// Writer 逐行生成预览。通常 Save 直接写库，在每行的保存点内执行。
// 提供 Flush 时 Save 必须只在内存中准备数据，全部行合法后才一次写库，预览也走同样的写入。
// 批量写入时，Flush 可按行序补齐归类等由数据库决定的最终结果。
type Writer struct {
	Save  func(Row) (Outcome, error)
	Flush func([]Outcome) error
}

func (w Writer) apply(ctx context.Context, tx *sql.Tx, row Row) (Outcome, error) {
	if w.Flush != nil {
		if err := ctx.Err(); err != nil {
			return Outcome{}, err
		}
		return w.Save(row)
	}
	if _, err := tx.ExecContext(ctx, `SAVEPOINT import_row`); err != nil {
		return Outcome{}, err
	}
	outcome, err := w.Save(row)
	if err != nil {
		if _, rollbackErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT import_row`); rollbackErr != nil {
			return Outcome{}, rollbackErr
		}
	}
	// 回滚到保存点并不会释放它，错误较多的表格也只保留一个保存点。
	if _, releaseErr := tx.ExecContext(ctx, `RELEASE SAVEPOINT import_row`); releaseErr != nil {
		return Outcome{}, releaseErr
	}
	return outcome, err
}

// Run 在事务里逐行处理表格。预览也走真正的写入，最后由调用方回滚，所以看到的就是写入后的样子。
// 一行出错不影响检查后面的行，但整份都不会写入。带了预览编号、结果又和预览一致时才返回 nil。
// reason 把业务上的拒绝变成给人看的话；它不认识的错误是系统故障，直接中止。
func (u *Upload) Run(ctx context.Context, tx *sql.Tx, writer Writer, reason func(error) (string, bool)) (SheetImportResult, error) {
	result := SheetImportResult{Ignored: append([]string{}, u.Ignored...), Rows: make([]SheetImportLine, 0, len(u.Rows))}
	outcomes := make([]Outcome, len(u.Rows))
	for i, row := range u.Rows {
		line := SheetImportLine{Number: row.Number, Changes: []SheetImportChange{}, Problems: []SheetImportProblem{}}
		outcome, err := writer.apply(ctx, tx, row)
		outcomes[i] = outcome
		line.Name = outcome.Name
		if err != nil {
			if line.Problems = u.problems(err, reason); len(line.Problems) == 0 {
				return result, fmt.Errorf("第 %d 行：%w", row.Number, err)
			}
			line.Action = Failed
			result.Failed++
		}
		result.Rows = append(result.Rows, line)
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if result.Failed == 0 && writer.Flush != nil {
		if err := writer.Flush(outcomes); err != nil {
			return result, err
		}
	}
	digest := sha256.New()
	digest.Write(u.fileHash[:])
	preview := json.NewEncoder(digest)
	for i, outcome := range outcomes {
		line := &result.Rows[i]
		if line.Action == Failed {
			continue
		}
		// 新增编号由数据库写入时生成。已有记录即使名称没变，也要核对原编号。
		if err := preview.Encode(append([]string{outcome.Before["id"]}, outcome.References...)); err != nil {
			return result, err
		}
		line.Changes = u.table.changes(outcome)
		switch {
		case outcome.Before == nil:
			line.Action = Create
			result.Created++
		case len(line.Changes) == 0:
			line.Action = Same
			result.Unchanged++
		default:
			line.Action = Update
			result.Updated++
		}
	}
	if result.Failed > 0 {
		return result, ErrPreview
	}
	if err := preview.Encode(result.Rows); err != nil {
		return result, err
	}
	result.PreviewID = hex.EncodeToString(digest.Sum(nil))
	switch u.previewID {
	case "":
		return result, ErrPreview
	case result.PreviewID:
		result.Applied = true
		return result, nil
	}
	return result, httpx.ReleaseConflict("预览之后数据有变化，没有导入。请重新预览")
}

func (t Table) changes(o Outcome) []SheetImportChange {
	out := []SheetImportChange{}
	for _, c := range t.Columns {
		if from, to := o.Before[c.Key], o.After[c.Key]; !c.View && c.Key != "id" && from != to {
			out = append(out, SheetImportChange{Column: c.Title, From: from, To: to})
		}
	}
	return out
}

// problems 把一行的错误对到列上。认不出来的错误返回空。
func (u *Upload) problems(err error, reason func(error) (string, bool)) []SheetImportProblem {
	fields, ok := httpx.AsFieldErrors(err)
	if !ok {
		if message, ok := reason(err); ok {
			return []SheetImportProblem{{Message: message}}
		}
		return nil
	}
	var out []SheetImportProblem
	for _, field := range fields.List() {
		key := field.Field
		if end := strings.IndexAny(key, ".["); end > 0 { // labels.env、hostNames[2]
			key = key[:end]
		}
		problem := SheetImportProblem{Message: field.Message}
		for _, c := range u.table.Columns {
			if c.Key == key {
				problem.Column = c.Title
			}
		}
		out = append(out, problem)
	}
	return out
}
