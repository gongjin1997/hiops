package platform

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/legacyappmodel"
	"hiops/internal/legacydelivery"
	"hiops/internal/legacytransfer"
)

func deliveryPathAliases(env, method string, content bool) []businessRoute {
	suffix := "/system/environments/" + env + "/delivery-files"
	if content {
		suffix += "/content"
	}
	return []businessRoute{
		{method, apiV1Prefix + suffix},
		{method, legacyAPIV1Prefix + suffix},
	}
}

func deliveryLibraryRoutes(env, method string, content bool) []businessRoute {
	routes := deliveryPathAliases(env, method, content)
	switch {
	case (method == http.MethodGet || method == http.MethodHead) && !content:
		routes = append(routes, businessRoute{"GET", legacydelivery.TemplateFileListPath})
	case (method == http.MethodGet || method == http.MethodHead) && content:
		routes = append(routes,
			businessRoute{"GET", "/liveops/model/api/deploy/file/download/obs"},
			businessRoute{"POST", legacydelivery.FilePreviewPath},
			businessRoute{"POST", legacytransfer.Prefix + "downLoadFile"})
	case method == http.MethodPut && content:
		routes = append(routes, businessRoute{"POST", legacytransfer.Prefix + "upLoadFile"})
	}
	return routes
}

func (s *Server) authorizeLibraryTransfer(r *http.Request, tx *sql.Tx, filename string, write bool) (bool, error) {
	if !s.options.Delivery.Storage.IsNative() || !strings.HasPrefix(filename, deliveryFileRoot) {
		return true, nil
	}
	method := http.MethodGet
	if write {
		method = http.MethodPut
	}
	return s.authorizeLegacyRoutes(r, tx, write, deliveryLibraryRoutes(s.legacyProject(), method, true))
}

func (s *Server) authorizeLegacyRoutes(r *http.Request, tx *sql.Tx, write bool, routes []businessRoute) (bool, error) {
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
			{http.MethodPost, legacydelivery.CatalogPrefix + "/script/import"},
			{http.MethodPost, legacyappmodel.FilePrefix + "/upLoadAppModel/json"},
			{http.MethodPost, legacyappmodel.SyncPrefix + "/importJson"},
		}
	}
	return []businessRoute{
		{http.MethodPost, legacydelivery.CatalogPrefix + "/script/query"},
		{http.MethodPost, legacyappmodel.Prefix + "/query"},
	}
}

func (s *Server) authorizeLibraryModel(r *http.Request, tx *sql.Tx, write bool) (bool, error) {
	if s.options.Delivery.Models != (legacydelivery.ModelGateway{}) {
		return true, nil
	}
	return s.authorizeLegacyRoutes(r, tx, write, libraryModelRoutes(write))
}

func (s *Server) openLegacyLibraryRead(w http.ResponseWriter, r *http.Request, content bool) (*sql.Tx, bool) {
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		internalError(w, err)
		return nil, false
	}
	ok, err := s.authorizeLegacyRoutes(r, tx, false, deliveryLibraryRoutes(s.legacyProject(), http.MethodGet, content))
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

func (s *Server) authorizeLibraryObjectRead(r *http.Request, tx *sql.Tx) (bool, error) {
	return s.authorizeLegacyRoutes(r, tx, false, deliveryLibraryRoutes(s.legacyProject(), http.MethodGet, true))
}

// The stack editor may list file metadata under its own read route. Returning
// configuration contents also honors the original system configuration GET.
func (s *Server) canReadStackConfigText(r *http.Request, tx *sql.Tx) (bool, error) {
	ctx, env, actor := r.Context(), s.legacyProject(), r.Header.Get("userid")
	role, err := deliveryMemberRole(ctx, tx, env, actor, "")
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || role != "admin" {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, env, role, actor, []businessRoute{{http.MethodGet, stackConfigSourceRead}}, true)
}
