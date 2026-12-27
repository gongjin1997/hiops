package version

import (
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"
)

// 产品版本全平台共用，引入完成（ready）后谁都能看。环境权限由各接口自己判断。
const readyVersion = `status='ready'`

func validVersionID(id string) bool {
	return id != "" && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

func requireReadyVersion(ctx context.Context, tx *sql.Tx, id string) error {
	if !validVersionID(id) {
		return sql.ErrNoRows
	}
	var ready bool
	return tx.QueryRowContext(ctx, `SELECT true FROM delivery_product_versions WHERE id=$1 AND `+readyVersion, id).Scan(&ready)
}

// readVersions 在同一个快照里读几个版本，缺一个就整体当作不存在。
func (s *Service) readVersions(ctx context.Context, ids ...string) ([]ProductVersion, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result := make([]ProductVersion, len(ids))
	for i, id := range ids {
		if err := requireReadyVersion(ctx, tx, id); err != nil {
			return nil, err
		}
		if result[i], err = loadVersion(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	return result, tx.Commit()
}

// GetReadyVersion 给交付计划用：只认已经引入完成的版本。
func (s *Service) GetReadyVersion(ctx context.Context, id string) (ProductVersion, error) {
	versions, err := s.readVersions(ctx, id)
	if err != nil {
		return ProductVersion{}, err
	}
	return versions[0], nil
}
