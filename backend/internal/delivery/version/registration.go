package version

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

var (
	errRegistrationComment  = errors.New("登记备注最多 256 个字符，不能包含空字符")
	errIdentity             = errors.New("请指定登记环境和有效的执行账号，账号限 1 至 32 位字母、数字、点、下划线或短横线")
	errSyncOptions          = errors.New("仅重试同步时不能同时指定执行账号或登记备注")
	errSyncPending          = errors.New("本环境仍有未登记脚本，请核对登记状态后再同步")
	errRegistrationDenied   = errors.New("无权在目标环境登记脚本")
	errRegistrationConflict = errors.New("脚本登记名称、状态、内容、规则或执行账号与已有登记冲突，未覆盖原登记")
	errInvalidScript        = errors.New("脚本不符合环境脚本库的登记规则")
	errRegistrationStorage  = errors.New("无法核实环境脚本登记，操作未提交")
	executionAccount        = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,32}$`)
)

// Do not expose SQL errors or environment details via the platform import error.
func registrationError(err error) error {
	switch err {
	case errIdentity, errRegistrationDenied, errRegistrationConflict, errInvalidScript:
		return err
	default:
		return errRegistrationStorage
	}
}

type registrationActor struct{ id, name, kind string }

func (a registrationActor) allow(ctx context.Context, db iam.AuthzQueryer, env, permission string) error {
	if a.kind != "" && a.kind != store.SubjectTypeUser && a.kind != store.SubjectTypePersonalToken {
		return errRegistrationDenied
	}
	scope := perm.ScopeEnvironment
	if permission == perm.PermSystemIntegrationWrite {
		scope = perm.ScopePlatform
	} else if env == "" {
		return errRegistrationDenied
	}
	dec, err := iam.Evaluate(ctx, db, iam.AuthzRequest{SubjectID: a.id, Permission: permission, ScopeType: scope, EnvID: env})
	if err != nil {
		return err
	}
	if !dec.Allowed {
		return errRegistrationDenied
	}
	return nil
}

func registrationComment(raw string) (string, error) {
	if utf8.RuneCountInString(raw) > 256 || strings.ContainsRune(raw, 0) {
		return "", errRegistrationComment
	}
	return strings.TrimSpace(raw), nil
}

type registrationTarget struct {
	env     string
	request RegisterVersionScriptsRequest
}

func (s *Service) registrationTarget(ctx context.Context, env string, actor registrationActor, req RegisterVersionScriptsRequest) (registrationTarget, error) {
	if err := actor.allow(ctx, s.DB, env, perm.PermOpsScriptWrite); err != nil {
		return registrationTarget{}, err
	}
	if req.SyncOnly && (req.ExecuteUser != "" || req.Comment != "") {
		return registrationTarget{}, errSyncOptions
	}
	if req.ExecuteUser != "" && !executionAccount.MatchString(req.ExecuteUser) {
		return registrationTarget{}, errIdentity
	}
	var err error
	req.Comment, err = registrationComment(req.Comment)
	if err != nil {
		return registrationTarget{}, err
	}
	return registrationTarget{env: env, request: req}, nil
}

// The default path retains Z5 fan-out. An explicit binding targets that
// environment alone. Neither the manifest nor a session default selects it.
func (s *Service) importTargets(ctx context.Context, actor registrationActor, binding *ImportScriptRegistration, hasScripts bool) ([]registrationTarget, error) {
	if binding != nil && (!hasScripts || strings.TrimSpace(binding.EnvironmentID) == "" || !executionAccount.MatchString(binding.ExecuteUser)) {
		return nil, errIdentity
	}
	if !hasScripts {
		return nil, nil
	}
	if err := actor.allow(ctx, s.DB, "", perm.PermSystemIntegrationWrite); err != nil {
		return nil, err
	}
	if binding != nil {
		target, err := s.registrationTarget(ctx, binding.EnvironmentID, actor, RegisterVersionScriptsRequest{ExecuteUser: binding.ExecuteUser})
		if err != nil {
			return nil, err
		}
		return []registrationTarget{target}, nil
	}
	ids, err := store.Rows(ctx, s.DB, func(rows *sql.Rows, id *string) error { return rows.Scan(id) },
		`SELECT id FROM env_environments WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	targets := make([]registrationTarget, 0, len(ids))
	for _, env := range ids {
		target, err := s.registrationTarget(ctx, env, actor, RegisterVersionScriptsRequest{})
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func (t registrationTarget) visibleVersion(ctx context.Context, tx *sql.Tx, id string) (ProductVersion, error) {
	if !validVersionID(id) {
		return ProductVersion{}, sql.ErrNoRows
	}
	if err := checkReady(ctx, tx, []string{id}, true); err != nil {
		return ProductVersion{}, err
	}
	return loadVersion(ctx, tx, id)
}

// Take the same lock as native script writers before rechecking current IAM.
// Lock the subject and membership until the environment and control rows commit.
func (t registrationTarget) lock(ctx context.Context, tx *sql.Tx, actor registrationActor, importing bool) error {
	if err := store.InEnvironment(ctx, tx, t.env, func() error { return store.LockScripts(ctx, tx, false) }); err != nil {
		return err
	}
	var admin bool
	if err := tx.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE`, actor.id).Scan(&admin); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errRegistrationDenied
		}
		return err
	}
	if !admin {
		var member bool
		if err := tx.QueryRowContext(ctx, `SELECT true FROM iam_memberships WHERE user_id=$1 AND environment_id=$2 FOR SHARE`, actor.id, t.env).Scan(&member); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errRegistrationDenied
			}
			return err
		}
	}
	if importing && !admin {
		return errRegistrationDenied
	}
	return actor.allow(ctx, tx, t.env, perm.PermOpsScriptWrite)
}

// RegisterVersionScriptsForEnv handles a single explicit registration. Workflow
// calls use PlanRegistration in their own transaction with the same account rules.
func (s *Service) RegisterVersionScriptsForEnv(ctx context.Context, envID, versionID string, req RegisterVersionScriptsRequest, actorID, actorName, actorType string) (VersionScriptsView, error) {
	actor := registrationActor{actorID, actorName, actorType}
	target, err := s.registrationTarget(ctx, envID, actor, req)
	if err != nil {
		return VersionScriptsView{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return VersionScriptsView{}, err
	}
	defer tx.Rollback()
	pv, err := target.visibleVersion(ctx, tx, versionID)
	if err != nil {
		return VersionScriptsView{}, err
	}
	// Recovery has the same authorization and live identity checks, but
	// must not register a script, add approval links or change accounts.
	if req.SyncOnly {
		if err := target.lock(ctx, tx, actor, false); err != nil {
			return VersionScriptsView{}, err
		}
	} else if err := target.register(ctx, tx, pv, actor, false); err != nil {
		return VersionScriptsView{}, err
	}
	view, err := target.view(ctx, tx, pv)
	if err != nil {
		return VersionScriptsView{}, err
	}
	if !view.AllApproved {
		if req.SyncOnly {
			return VersionScriptsView{}, errSyncPending
		}
		return VersionScriptsView{}, errRegistrationConflict
	}
	if err := tx.Commit(); err != nil {
		return VersionScriptsView{}, err
	}
	if s.OnVersionEnvSync != nil {
		if err := s.OnVersionEnvSync(ctx, envID, pv, actorID); err != nil {
			return VersionScriptsView{}, errors.New("版本脚本已核对，但当前环境自带模板或清单同步失败，请稍后重试")
		}
	}
	return view, nil
}
