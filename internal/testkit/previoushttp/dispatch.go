package previoushttp

import (
	"database/sql"
	"errors"
	auditpkg "hiops/internal/audit"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam/menu"
	"hiops/internal/upgrade"
	"net/http"
	"strings"
)

const accountDirectoryPath = originalSystem + "/usermanager"

// The installed data stays in its original schema. Each additional environment
// has its own business tables, including tables in the release without an owner column.
func (s *scope) serveLegacyEnvironment(w http.ResponseWriter, r *http.Request, installed *http.ServeMux) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.Path == "/healthy" {
		installed.ServeHTTP(w, r)
		return
	}
	_, matchedPattern := installed.Handler(r)
	writeSpec, isReadOnly, policyFound := lookupLegacyWritePolicy(r, matchedPattern)
	if !isReadOnly && !policyFound {
		// Fail closed: unregistered legacy write routes are never allowed to execute (P5-01).
		if _, ok := s.IAMService().Actor(w, r); !ok {
			return
		}
		httpx.FailCode(w, http.StatusForbidden, httpx.ErrCodeForbidden, "该原接口写操作未登记权限，已拒绝", nil)
		return
	}
	if !isReadOnly && (writeSpec.Scope == httpx.ScopePlatform || writeSpec.Scope == httpx.ScopeAuthenticated) {
		// Enforce declared platform/authenticated IAM spec directly (bypassing legacy is_admin shortcuts).
		s.IAMService().AuthorizeMiddleware(writeSpec, func(w http.ResponseWriter, r *http.Request) {
			environment.RemovePageSelector(r)
			installed.ServeHTTP(w, r)
		})(w, r)
		return
	}
	a, ok := s.IAMService().Actor(w, r)
	if !ok {
		return
	}
	if !s.IAMService().EnforcePasswordGate(w, r, a) {
		return
	}
	if isReadOnly && a.IsAdmin && (r.URL.Path == auditpkg.OperationLogPath || r.URL.Path == accountDirectoryPath || strings.HasPrefix(r.URL.Path, upgrade.InstallationAPI+"/")) {
		environment.RemovePageSelector(r)
		installed.ServeHTTP(w, r)
		return
	}
	env, err := s.EnvironmentService().BusinessEnvironment(r, a.ID)
	if errors.Is(err, sql.ErrNoRows) {
		if _, explicit := environment.RequestedBusinessEnvironment(r); explicit {
			httpx.Fail(w, 403, "此页面的环境已不可访问，请重新选择环境")
			return
		}
		if isReadOnly && a.IsAdmin && strings.HasPrefix(r.URL.Path, menu.MenuPrefix) {
			installed.ServeHTTP(w, r)
			return
		}
		if isReadOnly && a.IsAdmin && r.URL.Path == originalSystem+"/login" {
			// The global column editor reads a session profile before opening the menu.
			s.writePortalLogin(w, r, httpx.PortalViewer{ID: a.ID, Username: a.Username, Name: a.Name, Role: "admin"})
			return
		}
		httpx.Fail(w, 403, "账号尚未获得环境授权")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	environment.RemovePageSelector(r)
	r.SetPathValue("project", env.ID)
	// Administrative routes still re-check the member's current rights in their handler.
	scope, err := s.open(r.Context(), env.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !isReadOnly {
		r.SetPathValue("project", env.ID)
		spec := writeSpec
		spec.EnvParam = "project"
		s.IAMService().AuthorizeMiddleware(spec, func(w http.ResponseWriter, r *http.Request) {
			scope.mux.ServeHTTP(w, r)
		})(w, r)
		return
	}
	scope.mux.ServeHTTP(w, r)
}
