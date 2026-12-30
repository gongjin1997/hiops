package environment

import (
	"database/sql"
	"errors"
	"fmt"
	"hiops/internal/agentproto"
	"net/http"
	"strconv"
	"strings"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/release"
	"hiops/internal/schema"
	"hiops/internal/store"

	"github.com/lib/pq"
)

type EnvironmentView struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Level               string `json:"level,omitempty" enum:"manage,operate,read"`
	Class               string `json:"class"`
	MaintenanceReadOnly bool   `json:"maintenanceReadOnly"`
	Selected            bool   `json:"selected"`
}

const DefaultStageRoot = "/var/lib/hiops/stage"

type SystemEnvironmentView struct {
	EnvironmentView
	LocalDeploymentParameters bool   `json:"localDeploymentParameters"`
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
	MaintenanceReadOnly       *bool   `json:"maintenanceReadOnly,omitempty" label:"维护只读模式"`
	Name                      *string `json:"name" label:"环境名称" required:"true" minLength:"1" maxLength:"150"`
	Class                     *string `json:"class,omitempty" label:"环境类型" enum:"development,staging,production,custom"`
	Description               *string `json:"description,omitempty" label:"环境说明" maxLength:"1500"`
	StageRoot                 *string `json:"stageRoot,omitempty" label:"制品暂存根目录" maxLength:"256"`
	Revision                  *int    `json:"revision,omitempty" label:"环境修订号" minimum:"1"`
}

// EnvSystemUpdateRequest is the request payload for PATCH /api/v1/system/environments/{environment}.
type EnvSystemUpdateRequest struct {
	LocalDeploymentParameters *bool   `json:"localDeploymentParameters,omitempty" label:"启用本地部署参数"`
	MaintenanceReadOnly       *bool   `json:"maintenanceReadOnly,omitempty" label:"维护只读模式"`
	Name                      *string `json:"name,omitempty" label:"环境名称" minLength:"1" maxLength:"150"`
	Class                     *string `json:"class,omitempty" label:"环境类型" enum:"development,staging,production,custom"`
	Description               *string `json:"description,omitempty" label:"环境说明" maxLength:"1500"`
	StageRoot                 *string `json:"stageRoot,omitempty" label:"制品暂存根目录" maxLength:"256"`
	Revision                  *int    `json:"revision,omitempty" label:"环境修订号" minimum:"1"`
}

// EnvMemberSetRequest is the request payload for PUT /api/v1/system/environments/{environment}/members/{user}.
type EnvMemberSetRequest struct {
	Level string `json:"level" label:"成员权限级别" required:"true" enum:"manage,operate,read"`
}

const environmentColumns = `p.id,p.name,p.environment_class,p.maintenance_readonly`

const accessibleEnvironments = `SELECT ` + environmentColumns + `,CASE WHEN u.is_admin THEN 'manage' ELSE m.level END AS level
 FROM env_environments p
 JOIN iam_users u ON u.id=$1 AND ` + iam.ActiveLocalAccount + `
 LEFT JOIN iam_memberships m ON m.environment_id=p.id AND m.user_id=u.id
 LEFT JOIN iam_sessions current_session ON current_session.token_hash=$2
 AND current_session.user_id=$1 AND current_session.expires_at>clock_timestamp()
 WHERE p.deleted_at IS NULL AND (u.is_admin OR m.user_id IS NOT NULL)
 ORDER BY (p.id=current_session.environment_id) DESC NULLS LAST, (p.id=$3) DESC, p.name,p.id`

const systemEnvironmentColumns = environmentColumns + `,COALESCE(m.level,''),p.environment_description,p.environment_revision,p.local_deployment_parameters,p.stage_root`

const grantableLocalAccount = `(` + iam.ActiveLocalAccount + ` OR
 (u.account_status='pending' AND u.id<>'demo-user' AND u.password_hash IN ('pending-activation','pending-reset')))`

func (s *Service) RegisterSystemEnvironments(mux *http.ServeMux) {
	const system = "/system/environments"
	s.registerRegistrySettings(mux)
	s.registerDeliveryFiles(mux)
	s.registerSystemIntegrations(mux)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/environments", Response: []EnvironmentView{}, Scope: httpx.ScopeAuthenticated, Summary: "查询当前用户可访问的环境列表"}, s.listEnvironments)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: "/session/environment", Response: EnvironmentView{}, Scope: httpx.ScopeAuthenticated, Summary: "切换当前登录会话的默认环境", Request: EnvSessionSelectRequest{}}, s.selectEnvironment)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: system, Response: []SystemEnvironmentView{}, Permission: perm.PermSystemEnvironmentRead, AnyOf: []string{perm.PermEnvSettingsWrite}, Scope: httpx.ScopePlatform, Summary: "查询系统环境列表"}, s.readSystemEnvironments)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: system, Response: SystemEnvironmentView{}, Permission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopePlatform, Summary: "创建系统环境", Request: EnvSystemCreateRequest{}}, s.createSystemEnvironment)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: system + "/{environment}", Response: SystemEnvironmentView{}, Permission: perm.PermEnvSettingsWrite, PlatformPermission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopeEnvironment, DenyStatus: 404, Summary: "查询指定系统环境详情"}, s.readSystemEnvironments)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "PATCH", Pattern: system + "/{environment}", Response: SystemEnvironmentView{}, Permission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopePlatform, Summary: "更新指定系统环境配置", Request: EnvSystemUpdateRequest{}}, s.updateSystemEnvironment)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "DELETE", Pattern: system + "/{environment}", Response: struct {
		Deleted bool   `json:"deleted"`
		Id      string `json:"id"`
	}{}, Permission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopePlatform, Summary: "删除系统环境（标记删除，数据保留；安装时创建的环境和还有执行没结束的环境不能删）"}, s.deleteSystemEnvironment)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: system + "/{environment}/members", Response: []iam.EnvironmentMember{}, Permission: perm.PermEnvMemberWrite, PlatformPermission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopeEnvironment, DenyStatus: 404, Summary: "查询指定系统环境的成员列表"}, s.readSystemEnvironmentMembers)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: system + "/{environment}/members/lookup", Response: iam.EnvironmentMember{}, Permission: perm.PermEnvMemberWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, DenyStatus: 404, Summary: "按登录名查找可授权的环境成员账号"}, s.lookupSystemEnvironmentMember)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: system + "/{environment}/members/{user}", Response: iam.EnvironmentMember{}, Permission: perm.PermEnvMemberWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, DenyStatus: 404, Summary: "设置指定系统环境的成员权限级别", Request: EnvMemberSetRequest{}, DuringMaintenance: []string{"*"}}, s.writeSystemEnvironmentMember)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "DELETE", Pattern: system + "/{environment}/members/{user}", Response: struct {
		Ok bool `json:"ok"`
	}{}, Permission: perm.PermEnvMemberWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, DenyStatus: 404, Summary: "移除指定系统环境的成员权限", DuringMaintenance: []string{"*"}}, s.writeSystemEnvironmentMember)
}

func environmentSessionKey(r *http.Request) string {
	if c, err := r.Cookie(httpx.SessionCookieName); err == nil {
		return store.TokenDigest(c.Value)
	}
	return ""
}

func scanEnvironment(row interface{ Scan(...any) error }) (EnvironmentView, error) {
	var v EnvironmentView
	err := row.Scan(&v.ID, &v.Name, &v.Class, &v.MaintenanceReadOnly, &v.Level)
	return v, err
}

func scanSystemEnvironment(row interface{ Scan(...any) error }) (SystemEnvironmentView, error) {
	var v SystemEnvironmentView
	err := row.Scan(&v.ID, &v.Name, &v.Class, &v.MaintenanceReadOnly, &v.Level, &v.Description, &v.Revision, &v.LocalDeploymentParameters, &v.StageRoot)
	v.Builtin = v.ID == store.InstalledEnvironment
	return v, err
}

// activeEnvironment takes an already authenticated actor ID. Missing preference
// and revoked membership both fall back to the caller's first authorized scope.
func (s *Service) ActiveEnvironment(r *http.Request, actorID string) (EnvironmentView, error) {
	row := s.DB.QueryRowContext(r.Context(), accessibleEnvironments+` LIMIT 1`, actorID, environmentSessionKey(r), store.InstalledEnvironment)
	v, err := scanEnvironment(row)
	v.Selected = err == nil
	return v, err
}

func (s *Service) listEnvironments(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), accessibleEnvironments, actor.ID, environmentSessionKey(r), store.InstalledEnvironment)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer rows.Close()
	out := []EnvironmentView{}
	for rows.Next() {
		v, err := scanEnvironment(rows)
		if err != nil {
			httpx.ReadError(w, r, err)
			return
		}
		v.Selected = len(out) == 0
		out = append(out, v)
	}
	if err = rows.Err(); err != nil {
		httpx.ReadError(w, r, err)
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
	row := tx.QueryRowContext(ctx, `SELECT `+environmentColumns+`,CASE WHEN u.is_admin THEN 'manage' ELSE m.level END AS level
 FROM env_environments p
 JOIN iam_users u ON u.id=$2 AND `+iam.ActiveLocalAccount+`
 LEFT JOIN iam_memberships m ON m.environment_id=p.id AND m.user_id=u.id
 WHERE p.id=$1 AND p.deleted_at IS NULL AND (u.is_admin OR m.user_id IS NOT NULL)`, in.EnvironmentID, actor.ID)
	v, err := scanEnvironment(row)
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
	id := r.PathValue("environment")
	canReadAll := actor.IsAdmin
	if !canReadAll && s.IAM != nil {
		if ok, pErr := s.IAM.HasPlatformPermission(r.Context(), actor.ID, perm.PermSystemEnvironmentRead); pErr == nil && ok {
			canReadAll = true
		}
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT `+systemEnvironmentColumns+` FROM env_environments p
 LEFT JOIN iam_memberships m ON m.environment_id=p.id AND m.user_id=$1
 WHERE p.deleted_at IS NULL AND ($2 OR m.level='manage') AND ($3='' OR p.id=$3) ORDER BY p.name,p.id`, actor.ID, canReadAll, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []SystemEnvironmentView{}
	for rows.Next() {
		v, err := scanSystemEnvironment(rows)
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

func (in EnvSystemUpdateRequest) apply(v *SystemEnvironmentView) error {
	var fe httpx.FieldErrors
	if in.LocalDeploymentParameters != nil {
		v.LocalDeploymentParameters = *in.LocalDeploymentParameters
	}
	if in.MaintenanceReadOnly != nil {
		v.MaintenanceReadOnly = *in.MaintenanceReadOnly
	}
	if in.Name != nil {
		v.Name = strings.TrimSpace(*in.Name)
	}
	if in.Class != nil {
		v.Class = *in.Class
	}
	if in.Description != nil {
		v.Description = strings.TrimSpace(*in.Description)
	}
	if in.StageRoot != nil {
		v.StageRoot = strings.TrimSpace(*in.StageRoot)
	}
	if v.StageRoot == "" {
		v.StageRoot = DefaultStageRoot
	} else {
		v.StageRoot = strings.TrimRight(v.StageRoot, "/")
		if !agentproto.ValidStageRoot(v.StageRoot) {
			fe.Add("stageRoot", "制品暂存根目录须为有效绝对路径，不能是系统根目录")
		}
	}
	if !httpx.ValidLabel(v.Name) || strings.ContainsRune(v.Name, 0) {
		fe.Add("name", "请填写有效的环境名称")
	}
	switch v.Class {
	case "development", "staging", "production", "custom":
	default:
		fe.Add("class", "环境类型无效")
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
		case dbErr.Code == "23505" && dbErr.Constraint == "env_environments_name_key":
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
	v := SystemEnvironmentView{EnvironmentView: EnvironmentView{ID: store.UID(), Class: "custom", Level: perm.MemberLevelManage}, Revision: 1}
	if err := in.apply(&v); err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		httpx.ChangeHTTP(w, err)
		return
	}
	ctx := r.Context()
	tx, err := s.IAM.AccountTransaction(r, actor)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	defer tx.Rollback()
	err = store.RequireOne(tx.ExecContext(ctx, `INSERT INTO env_environments(id,name,environment_class,environment_description,maintenance_readonly,local_deployment_parameters,stage_root)
 VALUES($1,$2,$3,$4,$5,$6,$7)`, v.ID, v.Name, v.Class, v.Description, v.MaintenanceReadOnly, v.LocalDeploymentParameters, v.StageRoot))
	if err == nil {
		err = iam.SetUserEnvLevelTx(ctx, tx, v.ID, actor.ID, perm.LevelManage)
	}
	if err == nil {
		err = auditpkg.Record(ctx, tx, v.ID, actor.ID, "environment.create", v.Name)
	}
	if err == nil {
		if err = schema.CreateEnvironment(ctx, tx, v.ID); err == nil {
			err = s.OnCreated(ctx, tx, v.ID)
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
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
		in.MaintenanceReadOnly == nil && in.StageRoot == nil {
		httpx.Fail(w, 422, "缺少环境变更字段")
		return
	}
	ctx, id := r.Context(), r.PathValue("environment")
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
 LEFT JOIN iam_memberships m ON m.environment_id=p.id AND m.user_id=$1 WHERE p.id=$2 AND p.deleted_at IS NULL FOR NO KEY UPDATE OF p`, actor.ID, id)
	v, err := scanSystemEnvironment(row)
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
	if err = in.apply(&v); err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		httpx.ChangeHTTP(w, err)
		return
	}
	err = tx.QueryRowContext(ctx, `UPDATE env_environments SET name=$2,environment_class=$3,environment_description=$4,
 maintenance_readonly=$5,local_deployment_parameters=$6,stage_root=$7,
 environment_revision=environment_revision+1 WHERE id=$1 RETURNING environment_revision`, id, v.Name, v.Class, v.Description, v.MaintenanceReadOnly, v.LocalDeploymentParameters, v.StageRoot).Scan(&v.Revision)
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
	ctx, id := r.Context(), r.PathValue("environment")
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
	if id == store.InstalledEnvironment {
		httpx.Fail(w, 409, "安装时创建的环境不能删除")
		return
	}
	var active int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs
 WHERE environment_id=$1 AND status IN ('pending','running','unconfirmed')`, id).Scan(&active); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if active > 0 {
		httpx.Fail(w, 409, fmt.Sprintf("环境里还有 %d 个执行没有结束，等执行结束或终止后再删除", active))
		return
	}
	err = store.RequireOne(tx.ExecContext(ctx, `UPDATE env_environments SET deleted_at=clock_timestamp(),deleted_by=$2,
 environment_revision=environment_revision+1 WHERE id=$1`, id, actor.ID))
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
	return checkEnvironmentManagement(w, s.DB.QueryRowContext(r.Context(), store.EnvironmentAdministrationQuery, r.PathValue("environment"), actor.ID, canReadPlatform))
}

// Recheck management rights under the same locks as the write. Platform
// read permission alone never authorizes a registry or membership change.
func lockEnvironmentManagement(w http.ResponseWriter, r *http.Request, tx *sql.Tx, env, actorID string) bool {
	_, admin, err := iam.LockLocalSession(r, tx, actorID, false)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return false
	}
	if err := store.LockReleaseProject(r.Context(), tx, env); err != nil {
		httpx.InternalError(w, err)
		return false
	}
	return checkEnvironmentManagement(w, tx.QueryRowContext(r.Context(), store.EnvironmentAdministrationQuery, env, actorID, admin))
}

func checkEnvironmentManagement(w http.ResponseWriter, row *sql.Row) bool {
	var allowed bool
	if err := row.Scan(&allowed); err != nil {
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
	s.IAM.ListEnvironmentMembers(w, r, true)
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
	var member iam.EnvironmentMember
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
		var valid bool
		targetLevel, valid = perm.ParseMemberLevel(in.Level)
		if !valid {
			httpx.FailField(w, "level", "环境成员级别无效（仅支持 manage/operate/read）")
			return
		}
		in.Level = targetLevel.String()
	}
	environment, target := r.PathValue("environment"), r.PathValue("user")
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
	if !lockEnvironmentManagement(w, r, tx, environment, actor.ID) {
		return
	}
	if target == actor.ID {
		httpx.Fail(w, 409, "自己的环境权限需要由其他授权管理员调整")
		return
	}
	var member iam.EnvironmentMember
	var grantable bool
	err = tx.QueryRowContext(ctx, `SELECT u.id,u.username,u.name,COALESCE(m.level,''),u.account_status,`+grantableLocalAccount+`
 FROM iam_users u LEFT JOIN iam_memberships m ON m.user_id=u.id AND m.environment_id=$1
 WHERE u.id=$2 AND u.id<>'demo-user' FOR SHARE OF u`, environment, target).
		Scan(&member.ID, &member.Username, &member.Name, &member.Level, &member.Status, &grantable)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "本地账号不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if remove && member.Level == "" {
		httpx.Fail(w, 404, "环境成员不存在")
		return
	}
	if !remove && !grantable {
		httpx.Fail(w, 409, "此账号当前不可授权")
		return
	}
	if member.Level == perm.MemberLevelManage && targetLevel != perm.LevelManage {
		var another bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM iam_memberships m
 JOIN iam_users u ON u.id=m.user_id
 WHERE m.environment_id=$1 AND m.level='manage' AND u.id<>$2 AND `+iam.ActiveLocalAccount+`)`, environment, target).Scan(&another)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !another {
			httpx.Fail(w, 409, "环境需保留一名已启用的本地管理员")
			return
		}
	}
	if remove {
		err = iam.RemoveUserEnvLevelTx(ctx, tx, environment, target)
		if err == nil {
			err = iam.RevokeOtherSessionsTx(ctx, tx, target)
		}
		if err == nil {
			err = auditpkg.Record(ctx, tx, environment, actor.ID, "environment.member.remove", member.Username)
		}
	} else if member.Level != in.Level {
		err = iam.SetUserEnvLevelTx(ctx, tx, environment, target, targetLevel)
		if err == nil && member.Level != "" {
			err = iam.RevokeOtherSessionsTx(ctx, tx, target)
		}
		if err == nil {
			err = auditpkg.Record(ctx, tx, environment, actor.ID, "environment.member.set", member.Username+" / "+in.Level)
		}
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
		httpx.WriteJSON(w, 200, map[string]any{"ok": true})
		return
	}
	httpx.WriteJSON(w, 200, member)
}
