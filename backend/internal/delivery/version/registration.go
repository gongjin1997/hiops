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
	errIdentity             = errors.New("请指定有效的执行账号，账号限 1 至 32 位字母、数字、点、下划线或短横线")
	errRegistrationDenied   = errors.New("当前账号无权执行此操作")
	errRegistrationConflict = errors.New("脚本登记名称、状态、内容、规则或执行账号与已有登记冲突，未覆盖原登记")
	errInvalidScript        = errors.New("脚本不符合环境脚本库的登记规则")
	executionAccount        = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,32}$`)
)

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
func (t registrationTarget) lock(ctx context.Context, tx *sql.Tx, actor registrationActor) error {
	if err := store.InEnvironment(ctx, tx, t.env, func() error { return store.LockScripts(ctx, tx, false) }); err != nil {
		return err
	}
	return actor.lock(ctx, tx, t.env, perm.PermOpsScriptWrite)
}

func (a registrationActor) lock(ctx context.Context, tx *sql.Tx, env, permission string) error {
	var admin bool
	if err := tx.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE`, a.id).Scan(&admin); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errRegistrationDenied
		}
		return err
	}
	if !admin {
		if env == "" {
			return errRegistrationDenied
		}
		var member bool
		if err := tx.QueryRowContext(ctx, `SELECT true FROM iam_memberships WHERE user_id=$1 AND environment_id=$2 FOR SHARE`, a.id, env).Scan(&member); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errRegistrationDenied
			}
			return err
		}
	}
	return a.allow(ctx, tx, env, permission)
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
	if err := target.register(ctx, tx, pv, actor); err != nil {
		return VersionScriptsView{}, err
	}
	view, err := target.view(ctx, tx, pv)
	if err != nil {
		return VersionScriptsView{}, err
	}
	if !view.AllApproved {
		return VersionScriptsView{}, errRegistrationConflict
	}
	if err := tx.Commit(); err != nil {
		return VersionScriptsView{}, err
	}
	return view, nil
}
