package environment

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/release"
	"hiops/internal/store"

	"github.com/lib/pq"
)

const SystemEnvironmentSchema = `
ALTER TABLE projects
 ADD COLUMN environment_class text NOT NULL DEFAULT 'custom' CHECK (environment_class IN ('development','staging','production','custom')),
 ADD COLUMN environment_description text NOT NULL DEFAULT '',
 ADD COLUMN environment_settings jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(environment_settings)='object'),
 ADD COLUMN environment_revision integer NOT NULL DEFAULT 1 CHECK (environment_revision>0),
 ADD COLUMN environment_default_target text CHECK (environment_default_target IN ('development','staging','production','default'));

UPDATE projects p SET name = labels.new_name
FROM (VALUES ('main','默认项目','默认环境'), ('demo','演示项目','演示环境')) labels(id, old_name, new_name)
WHERE p.id=labels.id AND p.name=labels.old_name
 AND NOT EXISTS (SELECT 1 FROM projects existing WHERE existing.name=labels.new_name);

ALTER TABLE sessions ADD COLUMN environment_id text;
ALTER TABLE sessions ADD CONSTRAINT session_environment_membership
 FOREIGN KEY(environment_id,user_id) REFERENCES memberships(project_id,user_id)
 ON DELETE SET NULL (environment_id);
CREATE INDEX sessions_by_environment_member ON sessions(environment_id,user_id) WHERE environment_id IS NOT NULL;

CREATE OR REPLACE FUNCTION initialize_project_environments() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.environment_default_target IS NOT NULL THEN
  INSERT INTO project_environments(project_id,slug,name,protected)
  VALUES(NEW.id,NEW.environment_default_target,NEW.name,NEW.environment_class='production');
 ELSE
  INSERT INTO project_environments(project_id,slug,name,protected)
  VALUES(NEW.id,'production','生产环境',true),(NEW.id,'staging','预发布',false),(NEW.id,'development','开发环境',false)
  ON CONFLICT DO NOTHING;
 END IF;
 RETURN NEW;
END $$;
`

type EnvironmentView struct {
	AppID          string `json:"appId"`
	ID             string `json:"id"`
	Name           string `json:"name"`
	Role           string `json:"role"`
	Class          string `json:"class"`
	DefaultTarget  string `json:"defaultTarget"`
	LegacyDelivery bool   `json:"legacyDelivery"`
	Selected       bool   `json:"selected"`
}

const DefaultStageRoot = "/var/lib/hiops/stage"

// StageRootSchema (Migration v161, B02 Step 2) adds the per-environment artifact
// staging root directory (HIOPS_STAGE_ROOT) on env_environments.
const StageRootSchema = `
ALTER TABLE env_environments
 ADD COLUMN IF NOT EXISTS stage_root text NOT NULL DEFAULT '/var/lib/hiops/stage';
`

// SoftDeleteSchema (Migration v190, P6-15) lets an administrator delete an
// environment without removing its rows: deleted_at marks it gone, the entry
// points (environment lists, the route authorizer, schedulers) skip it, and its
// members, projects, runs and audit stay for later reference. The name is only
// unique among live environments, so it can be used again.
const SoftDeleteSchema = `
ALTER TABLE env_environments
 ADD COLUMN IF NOT EXISTS deleted_at timestamptz,
 ADD COLUMN IF NOT EXISTS deleted_by text NOT NULL DEFAULT '';
ALTER TABLE env_environments DROP CONSTRAINT IF EXISTS projects_name_key;
CREATE UNIQUE INDEX IF NOT EXISTS projects_name_key ON env_environments(name) WHERE deleted_at IS NULL;
`

type SystemEnvironmentView struct {
	EnvironmentView
	LocalDeploymentParameters bool   `json:"localDeploymentParameters"`
	Protected                 bool   `json:"protected"`
	MaintenanceReadOnly       bool   `json:"maintenanceReadOnly"`
	ChangeApprovalRequired    bool   `json:"changeApprovalRequired"`
	Description               string `json:"description"`
	StageRoot                 string `json:"stageRoot"`
	Revision                  int    `json:"revision"`
	// Builtin marks the environment created at install time; it cannot be deleted.
	Builtin bool `json:"builtin"`
}

// EnvSessionSelectRequest is the request payload for POST /api/v1/session/environment.
type EnvSessionSelectRequest struct {
	EnvironmentID string `json:"environmentId" label:"环境编号" required:"true" minLength:"1" maxLength:"128"`
}

// EnvSystemCreateRequest is the request payload for POST /api/v1/system/environments.
type EnvSystemCreateRequest struct {
	LocalDeploymentParameters *bool   `json:"localDeploymentParameters,omitempty" label:"启用本地部署参数"`
	Protected                 *bool   `json:"protected,omitempty" label:"默认目标受保护"`
	MaintenanceReadOnly       *bool   `json:"maintenanceReadOnly,omitempty" label:"维护只读模式"`
	ChangeApprovalRequired    *bool   `json:"changeApprovalRequired,omitempty" label:"变更审批开关（已停用兼容字段）"`
	DefaultTarget             *string `json:"defaultTarget,omitempty" label:"默认部署目标" enum:"development,staging,production,default"`
	Name                      *string `json:"name" label:"环境名称" required:"true" minLength:"1" maxLength:"150"`
	Class                     *string `json:"class,omitempty" label:"环境类型" enum:"development,staging,production,custom"`
	Description               *string `json:"description,omitempty" label:"环境说明" maxLength:"1500"`
	StageRoot                 *string `json:"stageRoot,omitempty" label:"制品暂存根目录" maxLength:"256"`
	Revision                  *int    `json:"revision,omitempty" label:"环境修订号" minimum:"1"`
}

// EnvSystemUpdateRequest is the request payload for PATCH /api/v1/system/environments/{env}.
type EnvSystemUpdateRequest struct {
	LocalDeploymentParameters *bool   `json:"localDeploymentParameters,omitempty" label:"启用本地部署参数"`
	Protected                 *bool   `json:"protected,omitempty" label:"默认目标受保护"`
	MaintenanceReadOnly       *bool   `json:"maintenanceReadOnly,omitempty" label:"维护只读模式"`
	ChangeApprovalRequired    *bool   `json:"changeApprovalRequired,omitempty" label:"变更审批开关（已停用兼容字段）"`
	DefaultTarget             *string `json:"defaultTarget,omitempty" label:"默认部署目标" enum:"development,staging,production,default"`
	Name                      *string `json:"name,omitempty" label:"环境名称" minLength:"1" maxLength:"150"`
	Class                     *string `json:"class,omitempty" label:"环境类型" enum:"development,staging,production,custom"`
	Description               *string `json:"description,omitempty" label:"环境说明" maxLength:"1500"`
	StageRoot                 *string `json:"stageRoot,omitempty" label:"制品暂存根目录" maxLength:"256"`
	Revision                  *int    `json:"revision,omitempty" label:"环境修订号" minimum:"1"`
}

// EnvMemberSetRequest is the request payload for PUT /api/v1/system/environments/{env}/members/{user}.
type EnvMemberSetRequest struct {
	Role  string `json:"role,omitempty" label:"兼容成员角色" enum:"admin,operator,viewer,auditor"`
	Level string `json:"level,omitempty" label:"成员权限级别" enum:"manage,operate,read"`
}

type EnvironmentMember struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name"`
	Role     string `json:"role,omitempty"`
	Level    string `json:"level,omitempty"`
	Status   string `json:"status"`
}

// Keep historical deployment targets attached to their existing scopes. The
// fallback gives a stable choice to environments that predate an explicit target.
const environmentColumns = `p.id,p.name,p.environment_class,
 COALESCE(p.environment_default_target,(SELECT e.slug FROM env_targets e WHERE e.project_id=p.id
 ORDER BY CASE e.slug WHEN 'staging' THEN 0 WHEN 'development' THEN 1 WHEN 'production' THEN 3 ELSE 2 END,e.slug LIMIT 1),'')`

const accessibleEnvironments = `SELECT ` + environmentColumns + `,CASE WHEN u.is_admin THEN 'admin' ELSE m.role END AS role
 FROM env_environments p
 JOIN iam_users u ON u.id=$1 AND ` + iam.ActiveLocalAccount + `
 LEFT JOIN iam_memberships m ON m.project_id=p.id AND m.user_id=u.id
 LEFT JOIN iam_sessions current_session ON current_session.token_hash=$2
 AND current_session.user_id=$1 AND current_session.expires_at>clock_timestamp()
 WHERE p.deleted_at IS NULL AND (u.is_admin OR m.user_id IS NOT NULL)
 ORDER BY (p.id=current_session.environment_id) DESC NULLS LAST, (p.id=$3) DESC, p.name,p.id`

const systemEnvironmentColumns = environmentColumns + `,COALESCE(m.role,''),p.environment_description,p.default_target_protected,p.maintenance_readonly,p.change_approval_required,p.environment_revision,p.local_deployment_parameters,COALESCE(NULLIF(p.stage_root,''),'` + DefaultStageRoot + `')`

const grantableLocalAccount = `(` + iam.ActiveLocalAccount + ` OR
 (u.account_status='pending' AND u.id<>'demo-user' AND u.password_hash IN ('pending-activation','pending-reset')))`

func (s *Service) RegisterSystemEnvironments(mux *http.ServeMux) {
	const system = "/system/environments"
	s.registerRegistrySettings(mux)
	s.registerDeliveryFiles(mux)
	s.registerSystemIntegrations(mux)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "GET", Pattern: "/environments", Response: []EnvironmentView{}, Scope: httpx.ScopeAuthenticated, Summary: "查询当前用户可访问的环境列表"}, s.listEnvironments)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "POST", Pattern: "/session/environment", Response: EnvironmentView{}, Scope: httpx.ScopeAuthenticated, Summary: "切换当前登录会话的默认环境", Request: EnvSessionSelectRequest{}}, s.selectEnvironment)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "GET", Pattern: system, Response: []SystemEnvironmentView{}, Permission: perm.PermSystemEnvironmentRead, AnyOf: []string{perm.PermEnvSettingsWrite}, Scope: httpx.ScopePlatform, Summary: "查询系统环境列表"}, s.readSystemEnvironments)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "POST", Pattern: system, Response: SystemEnvironmentView{}, Permission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopePlatform, Summary: "创建系统环境", Request: EnvSystemCreateRequest{}}, s.createSystemEnvironment)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "GET", Pattern: system + "/{env}", Response: SystemEnvironmentView{}, Permission: perm.PermEnvSettingsWrite, PlatformPermission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopeEnvironment, EnvParam: "env", DenyStatus: 404, Summary: "查询指定系统环境详情"}, s.readSystemEnvironments)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "PATCH", Pattern: system + "/{env}", Response: SystemEnvironmentView{}, Permission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopePlatform, Summary: "更新指定系统环境配置", Request: EnvSystemUpdateRequest{}}, s.updateSystemEnvironment)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "DELETE", Pattern: system + "/{env}", Response: struct {
		Deleted bool   `json:"deleted"`
		Id      string `json:"id"`
	}{}, Permission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopePlatform, Summary: "删除系统环境（标记删除，数据保留；安装时创建的环境和还有执行没结束的环境不能删）"}, s.deleteSystemEnvironment)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "GET", Pattern: system + "/{env}/members", Response: []EnvironmentMember{}, Permission: perm.PermEnvMemberWrite, PlatformPermission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopeEnvironment, EnvParam: "env", DenyStatus: 404, Summary: "查询指定系统环境的成员列表"}, s.readSystemEnvironmentMembers)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "GET", Pattern: system + "/{env}/members/lookup", Response: EnvironmentMember{}, Permission: perm.PermEnvMemberWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "env", DenyStatus: 404, Summary: "按登录名查找可授权的环境成员账号"}, s.lookupSystemEnvironmentMember)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "PUT", Pattern: system + "/{env}/members/{user}", Response: EnvironmentMember{}, Permission: perm.PermEnvMemberWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "env", DenyStatus: 404, Summary: "设置指定系统环境的成员权限级别", Request: EnvMemberSetRequest{}}, s.writeSystemEnvironmentMember)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "DELETE", Pattern: system + "/{env}/members/{user}", Response: struct {
		Ok              bool                 `json:"ok"`
		DeletedBindings []iam.RemovedBinding `json:"deletedBindings"`
	}{}, Permission: perm.PermEnvMemberWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "env", DenyStatus: 404, Summary: "移除指定系统环境的成员权限"}, s.writeSystemEnvironmentMember)
}

func environmentSessionKey(r *http.Request) string {
	if c, err := r.Cookie(httpx.SessionCookieName); err == nil {
		return store.TokenDigest(c.Value)
	}
	return ""
}

func (s *Service) publishedDeliveryAvailable(id string) bool {
	return id != "" && (id == s.LegacyProject() || s.EnvironmentDSN != "")
}

func (s *Service) scanEnvironment(row interface{ Scan(...any) error }) (EnvironmentView, error) {
	var v EnvironmentView
	err := row.Scan(&v.ID, &v.Name, &v.Class, &v.DefaultTarget, &v.Role)
	v.LegacyDelivery = s.publishedDeliveryAvailable(v.ID)
	v.AppID = v.ID
	if v.ID == s.LegacyProject() {
		v.AppID = s.LegacyAppID()
	}
	return v, err
}

func (s *Service) scanSystemEnvironment(row interface{ Scan(...any) error }) (SystemEnvironmentView, error) {
	var v SystemEnvironmentView
	err := row.Scan(&v.ID, &v.Name, &v.Class, &v.DefaultTarget, &v.Role, &v.Description, &v.Protected, &v.MaintenanceReadOnly, &v.ChangeApprovalRequired, &v.Revision, &v.LocalDeploymentParameters, &v.StageRoot)
	if strings.TrimSpace(v.StageRoot) == "" {
		v.StageRoot = DefaultStageRoot
	}
	v.LegacyDelivery = s.publishedDeliveryAvailable(v.ID)
	v.AppID = v.ID
	if v.ID == s.LegacyProject() {
		v.AppID = s.LegacyAppID()
		v.Builtin = true
	}
	return v, err
}

// activeEnvironment takes an already authenticated actor ID. Missing preference
// and revoked membership both fall back to the caller's first authorized scope.
func (s *Service) ActiveEnvironment(r *http.Request, actorID string) (EnvironmentView, error) {
	row := s.DB.QueryRowContext(r.Context(), accessibleEnvironments+` LIMIT 1`, actorID, environmentSessionKey(r), s.LegacyProject())
	v, err := s.scanEnvironment(row)
	v.Selected = err == nil
	return v, err
}

func (s *Service) listEnvironments(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), accessibleEnvironments, actor.ID, environmentSessionKey(r), s.LegacyProject())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []EnvironmentView{}
	for rows.Next() {
		v, err := s.scanEnvironment(rows)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		v.Selected = len(out) == 0
		out = append(out, v)
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func (s *Service) selectEnvironment(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	var in EnvSessionSelectRequest
	if !httpx.DecodeLimit(w, r, &in, 4<<10) {
		return
	}
	if !release.ValidReleaseText(in.EnvironmentID, 128) {
		httpx.FailField(w, "environmentId", "请选择环境")
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, _, err = iam.LockLocalSession(r, tx, actor.ID, false); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	row := tx.QueryRowContext(ctx, `SELECT `+environmentColumns+`,CASE WHEN u.is_admin THEN 'admin' ELSE m.role END AS role
 FROM env_environments p
 JOIN iam_users u ON u.id=$2 AND `+iam.ActiveLocalAccount+`
 LEFT JOIN iam_memberships m ON m.project_id=p.id AND m.user_id=u.id
 WHERE p.id=$1 AND p.deleted_at IS NULL AND (u.is_admin OR m.user_id IS NOT NULL)`, in.EnvironmentID, actor.ID)
	v, err := s.scanEnvironment(row)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "环境不存在或尚未授权")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var selected string
	err = tx.QueryRowContext(ctx, `UPDATE iam_sessions SET environment_id=$1, last_seen_at=clock_timestamp()
 WHERE token_hash=$2 AND user_id=$3 AND expires_at>clock_timestamp() RETURNING environment_id`, v.ID, environmentSessionKey(r), actor.ID).Scan(&selected)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 401, "会话已结束，请重新登录")
		return
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	v.Selected = true
	httpx.WriteJSON(w, 200, v)
}

func (s *Service) readSystemEnvironments(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	current, err := s.ActiveEnvironment(r, actor.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.InternalError(w, err)
		return
	}
	id := r.PathValue("env")
	canReadAll := actor.IsAdmin
	if !canReadAll && s.IAM != nil {
		if ok, pErr := s.IAM.HasPlatformPermission(r.Context(), actor.ID, perm.PermSystemEnvironmentRead); pErr == nil && ok {
			canReadAll = true
		}
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT `+systemEnvironmentColumns+` FROM env_environments p
 LEFT JOIN iam_memberships m ON m.project_id=p.id AND m.user_id=$1
 WHERE p.deleted_at IS NULL AND ($2 OR m.level='manage') AND ($3='' OR p.id=$3) ORDER BY p.name,p.id`, actor.ID, canReadAll, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []SystemEnvironmentView{}
	for rows.Next() {
		v, err := s.scanSystemEnvironment(rows)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		v.Selected = v.ID == current.ID
		out = append(out, v)
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if id != "" {
		if len(out) == 0 {
			httpx.Fail(w, 404, "环境不存在或尚未授权")
			return
		}
		httpx.WriteJSON(w, 200, out[0])
		return
	}
	if !canReadAll && len(out) == 0 {
		httpx.Fail(w, 403, "需要环境管理员权限")
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func environmentTarget(class string) string {
	switch class {
	case "development", "staging", "production":
		return class
	case "custom":
		return "default"
	default:
		return ""
	}
}

func (in EnvSystemUpdateRequest) apply(v *SystemEnvironmentView) error {
	var fe httpx.FieldErrors
	if in.LocalDeploymentParameters != nil {
		v.LocalDeploymentParameters = *in.LocalDeploymentParameters
	}
	if in.Protected != nil {
		v.Protected = *in.Protected
	}
	if in.MaintenanceReadOnly != nil {
		v.MaintenanceReadOnly = *in.MaintenanceReadOnly
	}
	// Z7 第 1 条：变更审批开关已下线，始终关闭。
	v.ChangeApprovalRequired = false
	if in.Name != nil {
		v.Name = strings.TrimSpace(*in.Name)
	}
	if in.Class != nil {
		v.Class = *in.Class
	}
	if in.DefaultTarget != nil {
		t := strings.TrimSpace(*in.DefaultTarget)
		switch t {
		case "development", "staging", "production", "default":
			v.DefaultTarget = t
		default:
			fe.Add("defaultTarget", "默认部署目标无效")
		}
	}
	if in.Description != nil {
		v.Description = strings.TrimSpace(*in.Description)
	}
	if in.StageRoot != nil {
		sr := strings.TrimSpace(*in.StageRoot)
		if sr == "" {
			sr = DefaultStageRoot
		} else {
			if !strings.HasPrefix(sr, "/") || strings.Contains(sr, "..") || strings.ContainsAny(sr, "\\\x00") || len(sr) > 256 {
				fe.Add("stageRoot", "制品暂存根目录必须为合法的绝对路径")
			} else {
				sr = strings.TrimRight(sr, "/")
				if sr == "" {
					fe.Add("stageRoot", "制品暂存根目录不能为系统根目录 /")
				}
			}
		}
		v.StageRoot = sr
	}
	if strings.TrimSpace(v.StageRoot) == "" {
		v.StageRoot = DefaultStageRoot
	}
	if !httpx.ValidLabel(v.Name) || strings.ContainsRune(v.Name, 0) {
		fe.Add("name", "请填写有效的环境名称")
	}
	if environmentTarget(v.Class) == "" {
		fe.Add("class", "环境类型无效")
	}
	if v.Class == "production" {
		v.Protected = true
	}
	if len(v.Description) > 1500 || strings.ContainsRune(v.Description, 0) {
		fe.Add("description", "环境说明无效或过长")
	}
	return fe.Err()
}

func environmentWriteError(w http.ResponseWriter, err error) {
	var dbErr *pq.Error
	if errors.As(err, &dbErr) {
		switch {
		case dbErr.Code == "23505" && dbErr.Constraint == "projects_name_key":
			httpx.Fail(w, 409, "环境名称已存在")
			return
		case dbErr.Code == "22P05" || dbErr.Code == "22003":
			httpx.Fail(w, 422, "环境设置包含无法保存的字符或数值")
			return
		}
	}
	httpx.ChangeHTTP(w, err)
}

func (s *Service) createSystemEnvironment(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.AccountAdmin(w, r)
	if !ok {
		return
	}
	var rawIn EnvSystemCreateRequest
	if !httpx.DecodeLimit(w, r, &rawIn, 20<<10) {
		return
	}
	in := EnvSystemUpdateRequest(rawIn)
	v := SystemEnvironmentView{EnvironmentView: EnvironmentView{ID: store.UID(), Class: "custom", Role: "admin"}, Revision: 1}
	if err := in.apply(&v); err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		httpx.ChangeHTTP(w, err)
		return
	}
	if v.DefaultTarget == "" {
		v.DefaultTarget = environmentTarget(v.Class)
	}
	if v.Class == "production" {
		v.Protected = true
	}
	v.LegacyDelivery = s.publishedDeliveryAvailable(v.ID)
	v.AppID = v.ID
	if v.ID == s.LegacyProject() {
		v.AppID = s.LegacyAppID()
	}
	ctx := r.Context()
	tx, err := s.IAM.AccountTransaction(r, actor)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO env_environments(id,name,environment_class,environment_description,default_target_protected,maintenance_readonly,change_approval_required,environment_default_target,local_deployment_parameters,stage_root)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, v.ID, v.Name, v.Class, v.Description, v.Protected, v.MaintenanceReadOnly, v.ChangeApprovalRequired, v.DefaultTarget, v.LocalDeploymentParameters, v.StageRoot)
	if err == nil && v.Protected {
		_, err = tx.ExecContext(ctx, `UPDATE env_targets SET protected=true WHERE project_id=$1 AND slug=$2`, v.ID, v.DefaultTarget)
	}
	if err == nil {
		err = iam.SyncLegacyMembershipBindingTx(ctx, tx, v.ID, actor.ID, "admin", actor.ID)
	}
	if err == nil {
		err = auditpkg.Record(ctx, tx, v.ID, actor.ID, "environment.create", v.Name)
	}
	if err == nil {
		for _, hook := range s.OnCreated {
			if hook == nil {
				continue
			}
			if hookErr := hook(ctx, tx, v.ID); hookErr != nil {
				httpx.InternalError(w, hookErr)
				return
			}
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		environmentWriteError(w, err)
		return
	}
	httpx.WriteJSON(w, 201, v)
}

func (s *Service) updateSystemEnvironment(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.AccountAdmin(w, r)
	if !ok {
		return
	}
	var in EnvSystemUpdateRequest
	if !httpx.DecodeLimit(w, r, &in, 20<<10) {
		return
	}
	if in.Name == nil && in.Class == nil && in.Description == nil && in.LocalDeploymentParameters == nil &&
		in.Protected == nil && in.MaintenanceReadOnly == nil && in.ChangeApprovalRequired == nil && in.DefaultTarget == nil && in.StageRoot == nil {
		httpx.Fail(w, 422, "缺少环境变更字段")
		return
	}
	ctx, id := r.Context(), r.PathValue("env")
	tx, err := s.IAM.AccountTransaction(r, actor)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	defer tx.Rollback()
	if err = store.LockReleaseProject(ctx, tx, id); err != nil {
		httpx.InternalError(w, err)
		return
	}
	row := tx.QueryRowContext(ctx, `SELECT `+systemEnvironmentColumns+` FROM env_environments p
 LEFT JOIN iam_memberships m ON m.project_id=p.id AND m.user_id=$1 WHERE p.id=$2 AND p.deleted_at IS NULL FOR NO KEY UPDATE OF p`, actor.ID, id)
	v, err := s.scanSystemEnvironment(row)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "环境不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if in.Revision != nil && *in.Revision != v.Revision {
		httpx.Fail(w, 409, "环境已更新，请刷新后重试")
		return
	}
	previousClass := v.Class
	previousProtected := v.Protected
	if err = in.apply(&v); err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		httpx.ChangeHTTP(w, err)
		return
	}
	if previousProtected && !v.Protected && (v.Class == "production" || strings.EqualFold(v.DefaultTarget, "production")) {
		httpx.Fail(w, 409, "生产环境须保留受保护审批策略")
		return
	}
	err = tx.QueryRowContext(ctx, `UPDATE env_environments SET name=$2,environment_class=$3,environment_description=$4,
 default_target_protected=$5,maintenance_readonly=$6,change_approval_required=$7,environment_default_target=$8,
 local_deployment_parameters=$9,stage_root=$10,
 environment_revision=environment_revision+1 WHERE id=$1 RETURNING environment_revision`, id, v.Name, v.Class, v.Description, v.Protected, v.MaintenanceReadOnly, v.ChangeApprovalRequired, v.DefaultTarget, v.LocalDeploymentParameters, v.StageRoot).Scan(&v.Revision)
	if err == nil && ((v.Class == "production" && previousClass != v.Class) || (v.Protected && !previousProtected)) {
		_, err = tx.ExecContext(ctx, `UPDATE env_targets SET protected=true,revision=revision+1
 WHERE project_id=$1 AND slug=$2 AND NOT protected`, id, v.DefaultTarget)
	}
	if err == nil {
		err = auditpkg.Record(ctx, tx, id, actor.ID, "environment.update", v.Name)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		environmentWriteError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, v)
}

// deleteSystemEnvironment soft-deletes an environment (P6-15): the row and
// everything recorded under it stay, deleted_at hides it from the entry points
// and frees its name. The installed environment cannot be deleted, nor one
// whose runs have not finished. Sessions that had it selected fall back to the
// next environment their user can open.
func (s *Service) deleteSystemEnvironment(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.AccountAdmin(w, r)
	if !ok {
		return
	}
	revision := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("revision")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			httpx.FailField(w, "revision", "环境修订号无效")
			return
		}
		revision = n
	}
	ctx, id := r.Context(), r.PathValue("env")
	tx, err := s.IAM.AccountTransaction(r, actor)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	defer tx.Rollback()
	if err = store.LockReleaseProject(ctx, tx, id); err != nil {
		httpx.InternalError(w, err)
		return
	}
	var name string
	var current int
	err = tx.QueryRowContext(ctx, `SELECT name,environment_revision FROM env_environments
 WHERE id=$1 AND deleted_at IS NULL FOR NO KEY UPDATE`, id).Scan(&name, &current)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "环境不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if revision != 0 && revision != current {
		httpx.Fail(w, 409, "环境已更新，请刷新后重试")
		return
	}
	if id == s.LegacyProject() {
		httpx.Fail(w, 409, "安装时创建的环境不能删除")
		return
	}
	var active int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs
 WHERE env_id=$1 AND status IN ('pending','running','unconfirmed')`, id).Scan(&active); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if active > 0 {
		httpx.Fail(w, 409, fmt.Sprintf("环境里还有 %d 个执行没有结束，等执行结束或终止后再删除", active))
		return
	}
	_, err = tx.ExecContext(ctx, `UPDATE env_environments SET deleted_at=clock_timestamp(),deleted_by=$2,
 environment_revision=environment_revision+1 WHERE id=$1`, id, actor.ID)
	if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE iam_sessions SET environment_id=NULL WHERE environment_id=$1`, id)
	}
	if err == nil {
		err = auditpkg.Record(ctx, tx, id, actor.ID, "environment.delete", name)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		environmentWriteError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"deleted": true, "id": id})
}

func (s *Service) readEnvironmentAdministrator(w http.ResponseWriter, r *http.Request) bool {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return false
	}
	canReadPlatform := actor.IsAdmin
	if !canReadPlatform && s.IAM != nil {
		if ok, pErr := s.IAM.HasPlatformPermission(r.Context(), actor.ID, perm.PermSystemEnvironmentRead); pErr == nil && ok {
			canReadPlatform = true
		}
	}
	var allowed bool
	err := s.DB.QueryRowContext(r.Context(), store.EnvironmentAdministrationQuery, r.PathValue("env"), actor.ID, canReadPlatform).Scan(&allowed)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !allowed {
		httpx.Fail(w, 404, "环境不存在或尚未授权管理")
	}
	return allowed
}

func (s *Service) readSystemEnvironmentMembers(w http.ResponseWriter, r *http.Request) {
	if !s.readEnvironmentAdministrator(w, r) {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT u.id,u.username,u.name,m.role,m.level,u.account_status
 FROM iam_memberships m JOIN iam_users u ON u.id=m.user_id WHERE m.project_id=$1 ORDER BY u.username`, r.PathValue("env"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []EnvironmentMember{}
	for rows.Next() {
		var member EnvironmentMember
		if err = rows.Scan(&member.ID, &member.Username, &member.Name, &member.Role, &member.Level, &member.Status); err != nil {
			httpx.InternalError(w, err)
			return
		}
		out = append(out, member)
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func (s *Service) lookupSystemEnvironmentMember(w http.ResponseWriter, r *http.Request) {
	if !s.readEnvironmentAdministrator(w, r) {
		return
	}
	username := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("username")))
	if !iam.UsernamePattern.MatchString(username) {
		httpx.FailField(w, "username", "请输入完整登录名")
		return
	}
	var member EnvironmentMember
	err := s.DB.QueryRowContext(r.Context(), `SELECT u.id,u.username,u.name,u.account_status
 FROM iam_users u WHERE u.username=$1 AND `+grantableLocalAccount, username).
		Scan(&member.ID, &member.Username, &member.Name, &member.Status)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "没有可授权的本地账号")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, member)
}

func (s *Service) writeSystemEnvironmentMember(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	var in EnvMemberSetRequest
	var targetLevel perm.Level
	remove := r.Method == http.MethodDelete
	if !remove {
		if !httpx.DecodeLimit(w, r, &in, 4<<10) {
			return
		}
		rawLevel := strings.TrimSpace(in.Level)
		if rawLevel == "" {
			rawLevel = strings.TrimSpace(in.Role)
		}
		var valid bool
		targetLevel, valid = perm.LegacyRoleToLevel(rawLevel)
		if !valid {
			httpx.FailField(w, "level", "环境成员级别无效（仅支持 manage/operate/read）")
			return
		}
		in.Role = perm.LevelToLegacyRole(targetLevel)
		in.Level = targetLevel.String()
	}
	environment, target := r.PathValue("env"), r.PathValue("user")
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	// Account lifecycle and other grants must not change the pool of usable
	// administrators between the check and the write.
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901650)"); err != nil {
		httpx.InternalError(w, err)
		return
	}
	_, platformAdmin, err := iam.LockLocalSession(r, tx, actor.ID, false)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if err = store.LockReleaseProject(ctx, tx, environment); err != nil {
		httpx.InternalError(w, err)
		return
	}
	var allowed bool
	err = tx.QueryRowContext(ctx, store.EnvironmentAdministrationQuery, environment, actor.ID, platformAdmin).Scan(&allowed)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !allowed {
		httpx.Fail(w, 404, "环境不存在或尚未授权管理")
		return
	}
	if target == actor.ID {
		httpx.Fail(w, 409, "自己的环境权限需要由其他授权管理员调整")
		return
	}
	var member EnvironmentMember
	var grantable bool
	err = tx.QueryRowContext(ctx, `SELECT u.id,u.username,u.name,COALESCE(m.role,''),COALESCE(m.level,''),u.account_status,`+grantableLocalAccount+`
 FROM iam_users u LEFT JOIN iam_memberships m ON m.user_id=u.id AND m.project_id=$1
 WHERE u.id=$2 AND u.id<>'demo-user' FOR SHARE OF u`, environment, target).
		Scan(&member.ID, &member.Username, &member.Name, &member.Role, &member.Level, &member.Status, &grantable)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "本地账号不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var hasAnyDirectBinding bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM iam_bindings WHERE subject_type='user' AND subject_id=$1 AND scope_env_id=$2
)`, target, environment).Scan(&hasAnyDirectBinding); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if remove && member.Role == "" && !hasAnyDirectBinding {
		httpx.Fail(w, 404, "环境成员不存在")
		return
	}
	if !remove && !grantable {
		httpx.Fail(w, 409, "此账号当前不可授权")
		return
	}
	if member.Role == "admin" && in.Role != "admin" {
		var another bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM iam_memberships m
 JOIN iam_users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.level='manage' AND u.id<>$2 AND `+iam.ActiveLocalAccount+`)`, environment, target).Scan(&another)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !another {
			httpx.Fail(w, 409, "环境需保留一名已启用的本地管理员")
			return
		}
	}
	var deletedBindings []iam.RemovedBinding
	if remove {
		deletedBindings, err = iam.RemoveAllUserEnvBindingsTx(ctx, tx, environment, target)
		if err == nil {
			err = iam.RevokeOtherSessionsTx(ctx, tx, target, "")
		}
		if err == nil {
			summary := member.Username
			if len(deletedBindings) > 0 {
				ids := make([]string, 0, len(deletedBindings))
				for _, b := range deletedBindings {
					label := b.RoleCode
					if label == "" {
						label = b.RoleID
					}
					ids = append(ids, label+":"+b.ScopeType)
				}
				summary += " [" + strings.Join(ids, ",") + "]"
			}
			err = auditpkg.Record(ctx, tx, environment, actor.ID, "environment.member.remove", summary)
		}
	} else if member.Role != in.Role || member.Level != in.Level {
		prevRole := member.Role
		err = iam.SetUserEnvLevelTx(ctx, tx, environment, target, targetLevel, actor.ID)
		if err == nil && prevRole != "" {
			err = iam.RevokeOtherSessionsTx(ctx, tx, target, "")
		}
		if err == nil {
			err = auditpkg.Record(ctx, tx, environment, actor.ID, "environment.member.set", member.Username+" / "+in.Level)
		}
		member.Role = in.Role
		member.Level = in.Level
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if remove {
		if deletedBindings == nil {
			deletedBindings = []iam.RemovedBinding{}
		}
		httpx.WriteJSON(w, 200, map[string]any{"ok": true, "deletedBindings": deletedBindings})
		return
	}
	httpx.WriteJSON(w, 200, member)
}
