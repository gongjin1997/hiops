package iam

import (
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"net/http"
	"strings"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "iam_legacy_portal_header",
		Operations: map[string]openapi.OperationOverride{
			"GET /ui/header/user": {Summary: "查询兼容门户页头当前用户信息"},
			"GET /ui/header/apps": {Summary: "查询兼容门户页头可访问环境应用列表"},
		},
	})
}

// The historical migration checksum is retained for installed databases.
const legacyPortalIdentitySchema = `
CREATE TABLE IF NOT EXISTS legacy_portal_identity_key(
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 private_key bytea NOT NULL
);
CREATE TABLE IF NOT EXISTS legacy_portal_project_apps(
 project_id text PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
 app_oid integer GENERATED ALWAYS AS IDENTITY (START WITH 50000) UNIQUE
);
CREATE OR REPLACE FUNCTION legacy_portal_identify_project() RETURNS trigger LANGUAGE plpgsql AS $function$
BEGIN
 INSERT INTO legacy_portal_project_apps(project_id) VALUES(NEW.id);
 RETURN NEW;
END;
$function$;
DROP TRIGGER IF EXISTS legacy_portal_identify_project ON projects;
CREATE TRIGGER legacy_portal_identify_project
 AFTER INSERT ON projects FOR EACH ROW EXECUTE FUNCTION legacy_portal_identify_project();
INSERT INTO legacy_portal_project_apps(project_id) SELECT id FROM projects ORDER BY id ON CONFLICT DO NOTHING;
`

const legacyPortalEnterpriseID = "88888888888888888888888888888888"

type legacyPortalRole struct {
	Code string `json:"roleCode"`
	Name string `json:"roleName"`
}

type legacyPortalUser struct {
	ID           string             `json:"userId"`
	OID          string             `json:"userOid"`
	Code         string             `json:"userCode"`
	Name         string             `json:"userName"`
	Alias        string             `json:"userAlias"`
	SID          string             `json:"sid"`
	EnterpriseID string             `json:"enterpriseId"`
	LoginType    string             `json:"loginType"`
	Roles        []legacyPortalRole `json:"roleList"`
}

type legacyPortalApp struct {
	OID             int                `json:"appOid"`
	ID              string             `json:"appId"`
	Name            string             `json:"appName"`
	Default         bool               `json:"isDefaultApp"`
	Status          int                `json:"status"`
	OwnerList       []any              `json:"ownerList"`
	Roles           []legacyPortalRole `json:"roleList"`
	Description     *string            `json:"description,omitempty"`
	CreatedBy       string             `json:"createdBy,omitempty"`
	CreatedDate     int64              `json:"createdDate,omitempty"`
	LastUpdatedBy   string             `json:"lastUpdatedBy,omitempty"`
	LastUpdatedDate int64              `json:"lastUpdatedDate,omitempty"`
}

func legacyPortalUserView(actor httpx.Actor, session string) legacyPortalUser {
	role := legacyPortalRole{"COMMON", "user"}
	if actor.IsAdmin {
		role = legacyPortalRole{"ADMIN", "admin"}
	}
	return legacyPortalUser{
		ID: actor.ID, OID: actor.ID, Code: actor.Username, Name: actor.Username, Alias: actor.Name,
		SID: strings.ToUpper(store.TokenDigest("hiops-portal-sid\x00" + session)[:32]), EnterpriseID: legacyPortalEnterpriseID,
		LoginType: "foundation", Roles: []legacyPortalRole{role},
	}
}

func (s *Service) LegacyPortalCurrentUser(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	sessionToken := ""
	if cookie, err := r.Cookie(httpx.SessionCookieName); err == nil && cookie != nil {
		sessionToken = cookie.Value
	}
	user := legacyPortalUserView(actor, sessionToken)
	httpx.WriteJSON(w, 200, user)
}

func (s *Service) LegacyPortalApps(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	const query = `
WITH apps AS (
	SELECT p.id, p.name,
	       CASE WHEN $5 THEN 'admin' ELSE m.role END AS role,
	       i.app_oid,
	       CASE WHEN p.id=$2 THEN $3 ELSE p.id END AS app_id
	FROM env_environments p
	JOIN env_portal_app_oids i ON i.project_id=p.id
	LEFT JOIN iam_memberships m ON m.project_id=p.id AND m.user_id=$1
	WHERE p.deleted_at IS NULL AND ($5 OR m.user_id IS NOT NULL)
)
SELECT id, name, app_id, role, app_oid FROM apps
WHERE ($4='' OR app_id ILIKE '%' || $4 || '%')
ORDER BY name, id`
	binding := s.LegacyProject()
	rows, err := s.DB.QueryContext(r.Context(), query, actor.ID, binding, s.LegacyAppID(), r.URL.Query().Get("appKey"), actor.IsAdmin)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	apps := make([]legacyPortalApp, 0)
	for rows.Next() {
		var app legacyPortalApp
		var project, role string
		if err = rows.Scan(&project, &app.Name, &app.ID, &role, &app.OID); err != nil {
			httpx.InternalError(w, err)
			return
		}
		app.Status = 1
		app.OwnerList = []any{}
		appRole := legacyPortalRole{"COMMON", "用户"}
		if role == "admin" {
			appRole = legacyPortalRole{"ADMIN", "管理员"}
			if project == binding {
				appRole = legacyPortalRole{httpx.LegacyPortalAdminRole, httpx.LegacyPortalAdminRoleName}
			}
		}
		app.Roles = []legacyPortalRole{appRole}

		apps = append(apps, app)
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, apps)
}
