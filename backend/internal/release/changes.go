package release

import (
	"context"
	"database/sql"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"net/http"
)

func ChangeKey(r *http.Request) (string, error) {
	k := r.Header.Get("Idempotency-Key")
	if !ValidReleaseText(k, 128) {
		return "", httpx.ChangeBad("请提供有效的 Idempotency-Key")
	}
	return k, nil
}
func AuthorizeChange(ctx context.Context, tx *sql.Tx, project, id string, requested perm.Level) error {
	return store.AuthorizeChange(ctx, tx, project, id, requested, &httpx.ReleaseError{Status: 403, Message: "无权执行当前变更操作"})
}
