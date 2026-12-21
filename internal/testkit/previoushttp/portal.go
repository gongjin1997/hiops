package previoushttp

import (
	auditpkg "hiops/internal/audit"
	"hiops/internal/configcenter"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/menu"
	"hiops/internal/iam/perm"
	"hiops/internal/node/salt"
	"hiops/internal/ops"
	"net/http"
)

const originalSystem = httpx.LegacyPrefix + "/system/api"

func (s *scope) portalAccess(w http.ResponseWriter, r *http.Request, admin bool) (httpx.PortalViewer, bool) {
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
			// 任务书 Z3 第 6 条：平台管理员一律 admin；环境成员按级别映射 manage→admin、operate→operator、read→viewer。
			if a.IsAdmin {
				a.Role = "admin"
			} else if iamRole, hasIAM := iam.AuthorizedEnvRole(r.Context(), s.LegacyProject()); hasIAM {
				a.Role = iamRole
			} else {
				lv, hasMember, err := iam.UserEnvLevel(r.Context(), s.DB, s.LegacyProject(), a.ID)
				if err != nil {
					httpx.InternalError(w, err)
					ok = false
				} else if hasMember {
					a.Role = perm.LevelToLegacyRole(lv)
				} else {
					httpx.Fail(w, 403, "没有该环境的访问权限")
					ok = false
				}
			}
		}
	}
	v := httpx.PortalViewer{ID: a.ID, Username: a.Username, Name: a.Name, Role: a.Role, App: s.LegacyAppID(), Environment: s.LegacyProject()}
	return v, ok
}
func (s *scope) registerOriginalPortal(mux *http.ServeMux) {
	cipherOpts := httpx.CipherOptions{
		ConfigKey: s.EnvironmentService().Delivery.CredentialKey,
		SM4Key:    s.options.SM4WorkKey,
		UseSM4:    s.options.EncryptUseSM4,
	}
	iamSvc := s.IAMService()
	menu.RegisterMenus(mux, s.DB, s.portalAccess)
	configcenter.RegisterSystemConfig(mux, s.DB, s.portalAccess, cipherOpts.ConfigKey)
	auditpkg.RegisterOperationLogs(mux, s.DB, s.portalAccess, cipherOpts.ConfigKey)
	ops.RegisterLegacyOps(mux, s.DB, s.portalAccess, cipherOpts, s.root.IAMService().AuthorizeMiddleware)
	salt.RegisterSalt(mux, s.DB, s.portalAccess, cipherOpts.ConfigKey)
	for _, method := range []string{"GET", "POST", "PUT", "DELETE"} {
		mux.HandleFunc(method+" "+accountDirectoryPath, iamSvc.AccountDirectory)
	}
	s.UpgradeService().RegisterRoutes(mux)
}
