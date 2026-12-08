package environment

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/httpx"
	"hiops/internal/software"
)

func (s *Service) deliveryPathAliases(env, method string, content bool) []businessRoute {
	suffix := "/system/environments/" + env + "/delivery-files"
	if content {
		suffix += "/content"
	}
	routes := []businessRoute{{Method: method, Path: "/api/v1" + suffix}}
	if s.LegacyAPIV1Prefix != "" {
		routes = append(routes, businessRoute{Method: method, Path: s.LegacyAPIV1Prefix + suffix})
	}
	return routes
}

func (s *Service) deliveryLibraryRoutes(env, method string, content bool) []businessRoute {
	routes := s.deliveryPathAliases(env, method, content)
	switch {
	case (method == http.MethodGet || method == http.MethodHead) && !content:
		routes = append(routes, businessRoute{Method: "GET", Path: delivery.TemplateFileListPath})
	case (method == http.MethodGet || method == http.MethodHead) && content:
		routes = append(routes,
			businessRoute{Method: "GET", Path: httpx.LegacyPrefix + "/model/api/deploy/file/download/" + httpx.LegacyStoreType},
			businessRoute{Method: "POST", Path: delivery.FilePreviewPath},
			businessRoute{Method: "POST", Path: software.TransferPrefix + "downLoadFile"})
	case method == http.MethodPut && content:
		routes = append(routes, businessRoute{Method: "POST", Path: software.TransferPrefix + "upLoadFile"})
	}
	return routes
}

func (s *Service) authorizeLibraryTransfer(r *http.Request, tx *sql.Tx, filename string, write bool) (bool, error) {
	if !s.Delivery.Storage.IsNative() || !strings.HasPrefix(filename, deliveryFileRoot) {
		return true, nil
	}
	method := http.MethodGet
	if write {
		method = http.MethodPut
	}
	return s.authorizeLegacyRoutes(r, tx, write, s.deliveryLibraryRoutes(s.legacyProject(), method, true))
}

func (s *Service) authorizeLegacyRoutes(r *http.Request, tx *sql.Tx, write bool, routes []businessRoute) (bool, error) {
	ctx, env, actor := r.Context(), s.legacyProject(), r.Header.Get("userid")
	lock := ""
	if write {
		if _, _, err := lockLocalSession(r, tx, actor, false); err != nil {
			var invalid *releaseError
			if errors.As(err, &invalid) {
				return false, nil
			}
			return false, err
		}
		if err := lockReleaseProject(ctx, tx, env); err != nil {
			return false, err
		}
		lock = " FOR SHARE OF m,u"
	}
	role, err := deliveryMemberRole(ctx, tx, env, actor, lock)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || write && !deliveryFileCanWrite(role) {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, env, role, actor, routes, true)
}

func libraryModelRoutes(write bool) []businessRoute {
	if write {
		return []businessRoute{
			{Method: http.MethodPost, Path: delivery.CatalogPrefix + "/script/import"},
			{Method: http.MethodPost, Path: deploy.FilePrefix + "/upLoadAppModel/json"},
			{Method: http.MethodPost, Path: deploy.SyncPrefix + "/importJson"},
		}
	}
	return []businessRoute{
		{Method: http.MethodPost, Path: delivery.CatalogPrefix + "/script/query"},
		{Method: http.MethodPost, Path: deploy.Prefix + "/query"},
	}
}

func (s *Service) authorizeLibraryModel(r *http.Request, tx *sql.Tx, write bool) (bool, error) {
	if s.Delivery.Models != (delivery.ModelGateway{}) {
		return true, nil
	}
	return s.authorizeLegacyRoutes(r, tx, write, libraryModelRoutes(write))
}

func (s *Service) openLegacyLibraryRead(w http.ResponseWriter, r *http.Request, content bool) (*sql.Tx, bool) {
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		internalError(w, err)
		return nil, false
	}
	ok, err := s.authorizeLegacyRoutes(r, tx, false, s.deliveryLibraryRoutes(s.legacyProject(), http.MethodGet, content))
	if ok && err == nil {
		return tx, true
	}
	_ = tx.Rollback()
	if err != nil {
		internalError(w, err)
	} else {
		fail(w, http.StatusForbidden, "当前环境尚未授予此业务接口权限")
	}
	return nil, false
}

func (s *Service) authorizeLibraryObjectRead(r *http.Request, tx *sql.Tx) (bool, error) {
	return s.authorizeLegacyRoutes(r, tx, false, s.deliveryLibraryRoutes(s.legacyProject(), http.MethodGet, true))
}

// The stack editor may list file metadata under its own read route. Returning
// configuration contents also honors the original system configuration GET.
func (s *Service) canReadStackConfigText(r *http.Request, tx *sql.Tx) (bool, error) {
	ctx, env, actor := r.Context(), s.legacyProject(), r.Header.Get("userid")
	role, err := deliveryMemberRole(ctx, tx, env, actor, "")
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || role != "admin" {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, env, role, actor, []businessRoute{{Method: http.MethodGet, Path: stackConfigSourceRead}}, true)
}
