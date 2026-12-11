package app

import (
	"database/sql"
	"errors"
	auditpkg "hiops/internal/audit"
	"hiops/internal/businesspage"
	"hiops/internal/configcenter"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/menu"
	"hiops/internal/node/salt"
	"hiops/internal/ops"
	"io"
	"net/http"
	"strings"
)

const originalSystem = httpx.LegacyPrefix + "/system/api"

func (s *Server) portalAccess(w http.ResponseWriter, r *http.Request, admin bool) (httpx.PortalViewer, bool) {
	r.SetPathValue("project", s.LegacyProject())
	iamSvc := s.IAMService()
	var a httpx.Actor
	var ok bool
	if admin {
		a, ok = iamSvc.AccountAdmin(w, r)
		a.Role = "admin"
	} else {
		a, ok = iamSvc.Actor(w, r)
		if ok {
			if iamRole, hasIAM := iam.AuthorizedEnvRole(r.Context(), s.LegacyProject()); hasIAM {
				a.Role = iamRole
			} else {
				var role string
				err := s.DB.QueryRowContext(r.Context(), "SELECT role FROM iam_memberships WHERE project_id=$1 AND user_id=$2", s.LegacyProject(), a.ID).Scan(&role)
				if err == nil {
					a.Role = role
				} else if errors.Is(err, sql.ErrNoRows) && a.IsAdmin && strings.HasPrefix(r.URL.Path, menu.MenuPrefix) {
					a.Role = "admin"
				} else if errors.Is(err, sql.ErrNoRows) {
					httpx.Fail(w, 403, "没有该环境的访问权限")
					ok = false
				} else {
					httpx.InternalError(w, err)
					ok = false
				}
			}
		}
	}
	v := httpx.PortalViewer{ID: a.ID, Username: a.Username, Name: a.Name, Role: a.Role, App: s.LegacyAppID(), Environment: s.LegacyProject()}
	if ok && !admin && (r.URL.Path == menu.MenuPrefix+"/root" || r.URL.Path == originalSystem+"/login") {
		codes, err := iamSvc.EffectiveMenuPermissions(r, a.ID)
		if err != nil {
			httpx.InternalError(w, err)
			return v, false
		}
		v.Permissions = codes
	}
	return v, ok
}
func (s *Server) registerOriginalPortal(mux *http.ServeMux) {
	cipherOpts := httpx.CipherOptions{
		ConfigKey: s.options.Delivery.CredentialKey,
		SM4Key:    s.options.SM4WorkKey,
		UseSM4:    s.options.EncryptUseSM4,
	}
	iamSvc := s.IAMService()
	menu.RegisterMenus(mux, s.DB, s.portalAccess)
	configcenter.RegisterSystemConfig(mux, s.DB, s.portalAccess, cipherOpts.ConfigKey)
	auditpkg.RegisterOperationLogs(mux, s.DB, s.portalAccess, cipherOpts.ConfigKey)
	ops.RegisterLegacyOps(mux, s.DB, s.portalAccess, cipherOpts, s.legacyRouteRegistry())
	salt.RegisterSalt(mux, s.DB, s.portalAccess, cipherOpts.ConfigKey)
	iamSvc.RegisterAccountDirectory(mux)
	s.UpgradeService().RegisterRoutes(mux)
	iamSvc.RegisterAccessPolicies(mux, false)
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		mux.HandleFunc(method+" "+originalSystem+"/login", s.portalLogin)
	}
}
func (s *Server) portalLogin(w http.ResponseWriter, r *http.Request) {
	user, ok := s.portalAccess(w, r, false)
	if !ok {
		return
	}
	s.writePortalLogin(w, r, user)
}

func (s *Server) writePortalLogin(w http.ResponseWriter, r *http.Request, user httpx.PortalViewer) {
	if r.Method == "DELETE" {
		if err := s.IAMService().EndSession(w, r); err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, 200, map[string]string{"code": "0000"})
		return
	}
	if r.Method == "PUT" {
		httpx.Fail(w, http.StatusForbidden, "权限由系统管理统一授予")
		return
	}
	code := "default"
	if user.Role == "admin" {
		code = "admin"
	}
	active := map[string]any{"roleCode": code, "enabled": true}
	roles := []any{active}
	perms := append([]string{"common.default.search"}, user.Permissions...)
	if active["roleCode"] == "admin" {
		perms = append(perms, "common.admin.operate")
	}
	appIDs := []string{}
	apps := map[string]any{}
	if user.App != "" {
		appIDs = append(appIDs, user.App)
		apps[user.App] = map[string]any{"appId": user.App, "roleList": roles}
	}
	u := map[string]any{"uid": user.Username, "w3Account": user.Username, "name": user.Name, "userUuid": user.ID, "enabled": true, "roleList": roles, "appIds": appIDs, "permlist": perms}
	httpx.WriteJSON(w, 200, map[string]any{"account": user.Username, "userId": user.Username, "name": user.Name, "uuid": user.ID, "envEn": httpx.LegacyPortalEnvEn, "envZh": httpx.LegacyPortalEnvEn, "needCheckFourNum": false,
		"version": httpx.LegacyPortalVersion, "status": "0000", "currentRole": active, "roleList": roles, "appids": apps, "userDto": u})
}

func (s *Server) gateOriginalDocument(w http.ResponseWriter, r *http.Request) bool {
	p := strings.TrimSuffix(r.URL.Path, "index.html")
	if !businesspage.IsDocument(r.URL.Path) {
		return true
	}
	actor, err := s.IAMService().SessionActor(r)
	if err == nil {
		var env environment.EnvironmentView
		env, err = s.EnvironmentService().BusinessEnvironment(r, actor.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			httpx.InternalError(w, err)
			return false
		}
		if errors.Is(err, sql.ErrNoRows) {
			if p == httpx.LegacyPrefix+"/systemcfg/" && actor.IsAdmin {
				// Platform management remains available to an admin without
				// membership. Released business pages must retain an explicit
				// stale scope so their requests cannot fall back to another one.
				id, explicit := environment.RequestedBusinessEnvironment(r)
				if explicit && id != "" {
					r.SetPathValue(environment.BusinessEnvironmentKey, id)
				} else if explicit {
					environment.UnavailableBusinessPage(w, r)
					return false
				}
				return true
			}
			if _, explicit := environment.RequestedBusinessEnvironment(r); explicit {
				environment.UnavailableBusinessPage(w, r)
				return false
			}
			target := "/account#"
			if actor.IsAdmin {
				target = httpx.LegacyPrefix + "/systemcfg/#/systemcfg/environments"
			}
			w.Header().Set("Cache-Control", "private, no-store")
			http.Redirect(w, r, target, http.StatusSeeOther)
			return false
		}
		r.SetPathValue(environment.BusinessEnvironmentKey, env.ID)
		return true
	}
	if !errors.Is(err, http.ErrNoCookie) && !errors.Is(err, sql.ErrNoRows) {
		httpx.InternalError(w, err)
		return false
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>Hand Infra OPS</title><script src="/login-required.js" defer></script><noscript><a href="/login">登录</a></noscript></html>`)
	}
	return false
}
