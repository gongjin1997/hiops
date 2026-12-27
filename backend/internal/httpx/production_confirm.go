package httpx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ErrCodeProductionConfirmRequired is returned (HTTP 422) when an execution action targets
// a production environment without matching confirmEnvironment == environment name (任务书 Z6).
const ErrCodeProductionConfirmRequired = "production_confirm_required"

// ErrCodeEnvironmentMaintenance 是环境维护只读时写操作返回的错误码（HTTP 409）。
const ErrCodeEnvironmentMaintenance = "environment_maintenance"

type environmentQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// RequireWritable 在环境维护只读时返回错误。登录用户的写操作由权限中间件统一检查，
// 定时启动的任务在启动前自己查。
func RequireWritable(ctx context.Context, q environmentQuerier, envID string) error {
	var readOnly bool
	err := q.QueryRowContext(ctx, `SELECT maintenance_readonly FROM env_environments WHERE id=$1`, envID).Scan(&readOnly)
	if err == nil && readOnly {
		return &ReleaseError{Status: http.StatusConflict, Code: ErrCodeEnvironmentMaintenance, Message: "环境正在维护，现在只能查看。维护结束后再操作"}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// CheckProductionConfirm validates that execution actions on a production environment carry
// confirmEnvironment equal to the environment's display name (任务书 Z6). Non-production
// environments never require confirmation.
func CheckProductionConfirm(envClass, envName, confirmEnvironment string) error {
	if !strings.EqualFold(strings.TrimSpace(envClass), "production") {
		return nil
	}
	want := strings.TrimSpace(envName)
	got := strings.TrimSpace(confirmEnvironment)
	if want != "" && got == want {
		return nil
	}
	return &ReleaseError{
		Status:  http.StatusUnprocessableEntity,
		Code:    ErrCodeProductionConfirmRequired,
		Message: fmt.Sprintf("生产环境执行须输入当前环境名称「%s」以确认", want),
		Details: map[string]any{"environmentName": want},
	}
}

// RequireProductionConfirm looks up envID in env_environments and enforces
// CheckProductionConfirm when environment_class == 'production'.
func RequireProductionConfirm(ctx context.Context, q environmentQuerier, envID, confirmEnvironment string) error {
	envID = strings.TrimSpace(envID)
	if q == nil || envID == "" {
		return nil
	}
	var envName, envClass string
	err := q.QueryRowContext(ctx, `SELECT coalesce(name,''), coalesce(environment_class,'') FROM env_environments WHERE id=$1`, envID).Scan(&envName, &envClass)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return CheckProductionConfirm(envClass, envName, confirmEnvironment)
}
