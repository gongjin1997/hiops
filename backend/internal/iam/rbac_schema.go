package iam

import (
	"context"
	"database/sql"
	iamperm "hiops/internal/iam/perm"
	// AuthorizationSchema defines the unified IAM authorization tables (Migration v105, 方案 7.7).
)

// SetUserEnvLevelTx gives a user one level in an environment. LevelNone ends the membership.
func SetUserEnvLevelTx(ctx context.Context, tx *sql.Tx, envID, userID string, lv iamperm.Level) error {
	if lv == iamperm.LevelNone || lv == iamperm.LevelPlatform {
		return RemoveUserEnvLevelTx(ctx, tx, envID, userID)
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO iam_memberships(environment_id, user_id, role, level, updated_at)
VALUES($1, $2, $3, $4, now())
ON CONFLICT(environment_id, user_id) DO UPDATE SET
  role = EXCLUDED.role,
  level = EXCLUDED.level,
  updated_at = now()`, envID, userID, iamperm.LevelToLegacyRole(lv), lv.String())
	return err
}

// RemoveUserEnvLevelTx ends a membership. Sessions of that user leave the environment.
func RemoveUserEnvLevelTx(ctx context.Context, tx *sql.Tx, envID, userID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM iam_memberships WHERE environment_id=$1 AND user_id=$2`, envID, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE iam_sessions SET environment_id=NULL WHERE environment_id=$1 AND user_id=$2`, envID, userID)
	return err
}
