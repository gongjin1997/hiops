package environment

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/store"
)

func (s *Service) AuthorizeLibraryTransfer(r *http.Request, tx *sql.Tx, filename string, write bool) (bool, error) {
	if !s.Delivery.Storage.IsNative() || !strings.HasPrefix(filename, deliveryFileRoot) {
		return true, nil
	}
	if !write {
		return s.AuthorizeLegacyAccess(r, tx, false)
	}
	// The legacy transfer writes the same native object as /delivery-files.
	// Only this write is a settings operation. Model imports retain the
	// business authorization in AuthorizeLegacyAccess.
	err := lockDeliveryFileWriter(r, tx, s.LegacyProject(), r.Header.Get("userid"))
	var denied *httpx.ReleaseError
	if errors.As(err, &denied) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) AuthorizeLegacyAccess(r *http.Request, tx *sql.Tx, write bool) (bool, error) {
	ctx, env, actor := r.Context(), s.LegacyProject(), r.Header.Get("userid")
	lock := ""
	if write {
		if _, _, err := iam.LockLocalSession(r, tx, actor, false); err != nil {
			var invalid *httpx.ReleaseError
			if errors.As(err, &invalid) {
				return false, nil
			}
			return false, err
		}
		if err := store.LockReleaseProject(ctx, tx, env); err != nil {
			return false, err
		}
		lock = " FOR SHARE OF u"
	}
	role, err := deliveryMemberRole(ctx, tx, env, actor, lock)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || write && role != "operator" && role != "admin" {
		return false, err
	}
	return true, nil
}

func (s *Service) OpenLegacyLibraryRead(w http.ResponseWriter, r *http.Request, _ bool) (*sql.Tx, bool) {
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return nil, false
	}
	ok, err := s.AuthorizeLegacyAccess(r, tx, false)
	if ok && err == nil {
		return tx, true
	}
	_ = tx.Rollback()
	if err != nil {
		httpx.InternalError(w, err)
	} else {
		httpx.Fail(w, http.StatusForbidden, "当前成员级别无此操作权限")
	}
	return nil, false
}

func (s *Service) CanReadStackConfigText(r *http.Request, tx *sql.Tx) (bool, error) {
	ctx, env, actor := r.Context(), s.LegacyProject(), r.Header.Get("userid")
	role, err := deliveryMemberRole(ctx, tx, env, actor, "")
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || role != "admin" {
		return false, err
	}
	return true, nil
}
