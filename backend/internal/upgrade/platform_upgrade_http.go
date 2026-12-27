package upgrade

import (
	"database/sql"
	"errors"
	"net/http"
	"os"

	"hiops/internal/httpx"
)

const upgradeLock = 785821901673

func (s *Service) readPlatformUpgrade() (Release, error) {
	rel, err := s.Source.Candidate()
	if errors.Is(err, os.ErrNotExist) {
		return rel, &httpx.ReleaseError{Status: 404, Message: "未检查到升级版本"}
	}
	if err != nil {
		return rel, &httpx.ReleaseError{Status: 422, Message: "离线升级包校验失败"}
	}
	return rel, nil
}

func checkLatestPlatformUpgrade(r *http.Request, tx *sql.Tx, rel Release) error {
	var schema int
	err := tx.QueryRowContext(r.Context(), `SELECT version FROM schema_version`).Scan(&schema)
	if err != nil {
		return err
	}
	if rel.SchemaVersion != schema {
		return &httpx.ReleaseError{Status: 409, Message: "升级包的数据库结构和现在的库不一致，不能直接换程序"}
	}
	var digest string
	err = tx.QueryRowContext(r.Context(), `SELECT digest FROM upgrade_platform_installs ORDER BY seq DESC LIMIT 1`).Scan(&digest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if digest == rel.BinaryDigest {
		return &httpx.ReleaseError{Status: 409, Message: "此发行已安装"}
	}
	var version string
	err = tx.QueryRowContext(r.Context(), `SELECT version FROM upgrade_records WHERE status='success' ORDER BY seq DESC LIMIT 1`).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if VersionValue(version) >= VersionValue(rel.Version) {
		return &httpx.ReleaseError{Status: 409, Message: "升级版本不高于最后安装的发行"}
	}
	return nil
}

func (s *Service) requireUpgradeAdmin(r *http.Request, tx *sql.Tx, actor string) error {
	_, admin, err := s.LockLocalSession(r, tx, actor, false)
	if err != nil {
		return err
	}
	if !admin {
		return &httpx.ReleaseError{Status: 403, Message: "平台管理权限已变更"}
	}
	return nil
}
