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

type productionEnvQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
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
func RequireProductionConfirm(ctx context.Context, q productionEnvQuerier, envID, confirmEnvironment string) error {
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
