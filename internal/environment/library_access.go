package environment

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/delivery/artifact"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/software"
	"hiops/internal/store"
)

func (s *Service) deliveryPathAliases(env, method string, content bool) []iam.BusinessRoute {
	suffix := "/system/environments/" + env + "/delivery-files"
	if content {
		suffix += "/content"
	}
	routes := []iam.BusinessRoute{{Method: method, Path: "/api/v1" + suffix}}
	if s.LegacyAPIV1Prefix != "" {
		routes = append(routes, iam.BusinessRoute{Method: method, Path: s.LegacyAPIV1Prefix + suffix})
	}
	return routes
}

func (s *Service) deliveryLibraryRoutes(env, method string, content bool) []iam.BusinessRoute {
	routes := s.deliveryPathAliases(env, method, content)
	switch {
	case (method == http.MethodGet || method == http.MethodHead) && !content:
		routes = append(routes, iam.BusinessRoute{Method: "GET", Path: artifact.TemplateFileListPath})
	case (method == http.MethodGet || method == http.MethodHead) && content:
		routes = append(routes,
			iam.BusinessRoute{Method: "GET", Path: httpx.LegacyPrefix + "/model/api/deploy/file/download/" + httpx.LegacyStoreType},
			iam.BusinessRoute{Method: "POST", Path: artifact.FilePreviewPath},
			iam.BusinessRoute{Method: "POST", Path: software.TransferPrefix + "downLoadFile"})
	case method == http.MethodPut && content:
		routes = append(routes, iam.BusinessRoute{Method: "POST", Path: software.TransferPrefix + "upLoadFile"})
	}
	return routes
}

func (s *Service) AuthorizeLibraryTransfer(r *http.Request, tx *sql.Tx, filename string, write bool) (bool, error) {
	if !s.Delivery.Storage.IsNative() || !strings.HasPrefix(filename, deliveryFileRoot) {
		return true, nil
	}
	method := http.MethodGet
	if write {
		method = http.MethodPut
	}
	return s.AuthorizeLegacyRoutes(r, tx, write, s.deliveryLibraryRoutes(s.LegacyProject(), method, true))
}

func (s *Service) AuthorizeLegacyRoutes(r *http.Request, tx *sql.Tx, write bool, routes []iam.BusinessRoute) (bool, error) {
	ctx, env, actor := r.Context(), s.LegacyProject(), r.Header.Get("userid")
	lock := ""
	if write {
		if _, _, err := iam.LockLocalSession(r, tx, actor, false); err != nil {
			var invalid *httpx.ReleaseError
			if errors.As(err, &invalid) {
				return false, nil
			}
			return false, err
		}
		if err := store.LockReleaseProject(ctx, tx, env); err != nil {
			return false, err
		}
		lock = " FOR SHARE OF u"
	}
	role, err := deliveryMemberRole(ctx, tx, env, actor, lock)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || write && !deliveryFileCanWrite(role) {
		return false, err
	}
	return iam.EvaluateBusinessPolicy(ctx, tx, env, role, actor, routes, true)
}

func libraryModelRoutes(write bool) []iam.BusinessRoute {
	if write {
		return []iam.BusinessRoute{
			{Method: http.MethodPost, Path: contract.FilePrefix + "/upLoadAppModel/json"},
			{Method: http.MethodPost, Path: contract.SyncPrefix + "/importJson"},
		}
	}
	return []iam.BusinessRoute{
		{Method: http.MethodPost, Path: contract.Prefix + "/query"},
	}
}

func (s *Service) AuthorizeLibraryModel(r *http.Request, tx *sql.Tx, write bool) (bool, error) {
	return s.AuthorizeLegacyRoutes(r, tx, write, libraryModelRoutes(write))
}

func (s *Service) OpenLegacyLibraryRead(w http.ResponseWriter, r *http.Request, content bool) (*sql.Tx, bool) {
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return nil, false
	}
	ok, err := s.AuthorizeLegacyRoutes(r, tx, false, s.deliveryLibraryRoutes(s.LegacyProject(), http.MethodGet, content))
	if ok && err == nil {
		return tx, true
	}
	_ = tx.Rollback()
	if err != nil {
		httpx.InternalError(w, err)
	} else {
		httpx.Fail(w, http.StatusForbidden, "当前环境尚未授予此业务接口权限")
	}
	return nil, false
}

func (s *Service) AuthorizeLibraryObjectRead(r *http.Request, tx *sql.Tx) (bool, error) {
	return s.AuthorizeLegacyRoutes(r, tx, false, s.deliveryLibraryRoutes(s.LegacyProject(), http.MethodGet, true))
}

// The stack editor may list file metadata under its own read route. Returning
// configuration contents also honors the original system configuration GET.
func (s *Service) CanReadStackConfigText(r *http.Request, tx *sql.Tx) (bool, error) {
	ctx, env, actor := r.Context(), s.LegacyProject(), r.Header.Get("userid")
	role, err := deliveryMemberRole(ctx, tx, env, actor, "")
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || role != "admin" {
		return false, err
	}
	return iam.EvaluateBusinessPolicy(ctx, tx, env, role, actor, []iam.BusinessRoute{{Method: http.MethodGet, Path: iam.StackConfigSourceRead}}, true)
}
