package envapi

import (
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/sheet"
)

// SheetRoutes 是一类记录的导入导出接口。
type SheetRoutes struct {
	Path, Label, Read, Write string
	Export, Template, Import http.HandlerFunc
}

// Exports 注册一类记录的导出、模板和导入。
func (a API) Exports(m *http.ServeMux, c SheetRoutes) {
	a.Handle(m, http.MethodPost, c.Path+"/export", c.Read, "导出"+c.Label+"表格", c.Export, sheet.SheetExportRequest{}, nil)
	a.Handle(m, http.MethodGet, c.Path+"/import-template", c.Read, "下载"+c.Label+"导入模板", c.Template, nil, nil)
	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/environments/{environment}" + c.Path + "/import", Permission: c.Write,
		Scope: httpx.ScopeEnvironment, Tag: a.Tag, Summary: "预览或写入" + c.Label + "导入表格",
		Request: sheet.SheetImportRequest{}, RequestMediaType: "multipart/form-data", Response: sheet.SheetImportResult{},
	}, c.Import)
}

// Import 读一份表格，逐行写入。没带预览凭据时只预览：照样执行一遍，再回滚。
// action 是审计动作；prepare 在事务里做好准备，返回处理一行的函数。
func (s Scope) Import(w http.ResponseWriter, r *http.Request, table sheet.Table, action string, prepare func(*sql.Tx, []sheet.Row) (sheet.Writer, error)) {
	upload, ok := table.Receive(w, r)
	if !ok {
		return
	}
	var result sheet.SheetImportResult
	err := s.commit(r.Context(), func(tx *sql.Tx) error {
		writer, err := prepare(tx, upload.Rows)
		if err != nil {
			return err
		}
		if result, err = upload.Run(r.Context(), tx, writer, reason); err != nil {
			return err
		}
		return s.Audit(r.Context(), tx, action, s.Env, map[string]any{"created": result.Created, "updated": result.Updated})
	})
	if err != nil && !errors.Is(err, sheet.ErrPreview) {
		Fail(w, err, "记录不存在")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

// reason 是业务拒绝的原因。不认识的错误不外传，返回 false。
func reason(err error) (string, bool) {
	var blocked Blocked
	var refused *httpx.ReleaseError
	switch {
	case errors.As(err, &blocked):
		return blocked.Message, true
	case errors.As(err, &refused) && refused.Status < http.StatusInternalServerError:
		return refused.Message, true
	}
	return "", false
}
