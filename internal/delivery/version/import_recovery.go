package version

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hiops/internal/httpx"
)

const (
	errUnknownStage  = httpx.Rejection("无法确认版本暂存目录的归属，已保留现场，请管理员核实后再试。")
	errUnknownTarget = httpx.Rejection("无法确认版本目标目录的归属，已保留现场，请管理员核实后再试。")
)

// CleanupStaleImports is also called on startup. The scan only finds
// candidates. An import may have finished (or been replaced) before we lock it.
func (s *Service) CleanupStaleImports(ctx context.Context) (int, error) {
	if s == nil || s.DB == nil || strings.TrimSpace(s.ArtifactStoreRoot) == "" {
		return 0, nil
	}
	base := strings.TrimSpace(s.ArtifactStoreRoot)
	rows, err := s.DB.QueryContext(ctx, `SELECT id, product, version FROM delivery_product_versions
WHERE scope='platform' AND env_id='' AND format_version=2 AND status='importing'
ORDER BY created_at, id`)
	if err != nil {
		return 0, err
	}
	type candidate struct{ id, product, version string }
	var all []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.product, &c.version); err != nil {
			rows.Close()
			return 0, err
		}
		all = append(all, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	var failures []error
	cleaned := 0
	for _, c := range all {
		if err := ctx.Err(); err != nil {
			return cleaned, err
		}
		lock, err := s.lockImport(ctx, base, c.product, c.version)
		if err == nil {
			var removed bool
			removed, err = lock.recoverImport(ctx, c.id, s.staleImportingTTL())
			lock.close()
			if removed {
				cleaned++
			}
		}
		if err != nil && !errors.Is(err, errImportBusy) {
			failures = append(failures, fmt.Errorf("%s@%s: %w", c.product, c.version, err))
		}
	}
	return cleaned, errors.Join(failures...)
}

// Re-read under both locks and a row lock, including for failed imports where
// the ready COMMIT may have succeeded but its acknowledgement was lost.
func (l *importLock) recoverImport(ctx context.Context, expectedID string, ttl time.Duration) (bool, error) {
	tx, err := l.conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var id string
	var expired bool
	err = tx.QueryRowContext(ctx, `SELECT id, created_at <= now() - $4 * interval '1 second'
FROM delivery_product_versions
WHERE scope='platform' AND env_id='' AND format_version=2 AND status='importing'
  AND product=$1 AND version=$2 AND ($3='' OR id=$3) FOR UPDATE`,
		l.product, l.version, expectedID, ttl.Seconds()).Scan(&id, &expired)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !versionStrPattern.MatchString(id) {
		return false, errors.New("暂存版本编号无效")
	}
	owned, err := l.owns(id)
	if err != nil {
		return false, err
	}
	// A missing/replaced lock file loses its generation. A matching
	// directory marker also proves which import created the files.
	if !owned {
		stage, target := filepath.Join(".staging", id), filepath.Join(l.product, l.version)
		stageErr := l.verifyDirectory(stage, id)
		targetErr := l.verifyDirectory(target, id)
		if stageErr == nil || targetErr == nil {
			if err = l.claim(id); err != nil {
				return false, err
			}
		} else if !expired {
			// Older binaries do not take either lock. Keep their grace period.
			return false, fmt.Errorf("产品版本 %s@%s %w", l.product, l.version, errImportBusy)
		} else if errors.Is(stageErr, errUnknownStage) && errors.Is(targetErr, os.ErrNotExist) {
			// This reservation never established ownership. A missing owner
			// on a pre-upgrade staging directory is not a lost lock.
			return false, stageErr
		}
	}
	if err = l.removeInterrupted(id); err != nil {
		return false, err
	}
	if err = l.checkStore(); err != nil {
		return false, err
	}
	if err = tx.QueryRowContext(ctx, `DELETE FROM delivery_product_versions
WHERE id=$1 AND status='importing' RETURNING id`, id).Scan(&id); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// Only a marker carried along by the atomic rename identifies a target as
// ours. An existing target could belong to another database sharing this store.
func (l *importLock) removeInterrupted(id string) error {
	if err := ensureStoreDir(l.root, ".staging"); err != nil {
		return err
	}
	if err := ensureStoreDir(l.root, l.product); err != nil {
		return err
	}
	target := filepath.Join(l.product, l.version)
	_, err := l.root.Lstat(target)
	hasTarget := err == nil
	if hasTarget {
		if err = l.verifyDirectory(target, id); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	stage := filepath.Join(".staging", id)
	if err := l.removeStage(stage, id); err != nil {
		return err
	}
	if hasTarget {
		// Never recursively remove a product/version path. A crash halfway
		// through deletion leaves only the generation-specific staging path.
		if err = l.verifyOwner(id); err != nil {
			return err
		}
		if err = l.root.Rename(target, stage); err != nil {
			return err
		}
		return l.removeStage(stage, id)
	}
	return nil
}

// Delete the marker last: a second interruption during cleanup must not
// leave a non-empty directory whose owner can no longer be established.
func (l *importLock) removeStage(stage, id string) error {
	info, err := l.root.Lstat(stage)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("暂存路径不是普通目录")
	}
	if err := l.verifyOwner(id); err != nil {
		return err
	}
	dir, err := l.root.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return err
	}
	// A crash can leave an empty directory just before creating or just
	// after removing the marker. Only rmdir is safe in that case.
	if len(entries) > 0 {
		if err = l.verifyDirectory(stage, id); err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.Name() != l.marker(id) {
				if err = dir.RemoveAll(entry.Name()); err != nil {
					return err
				}
			}
		}
		if err = dir.Remove(l.marker(id)); err != nil {
			return err
		}
	}
	return l.root.Remove(stage)
}

func (l *importLock) verifyDirectory(path, id string) error {
	info, err := l.root.Lstat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		marker, err := l.root.Lstat(filepath.Join(path, l.marker(id)))
		if err == nil && marker.Mode().IsRegular() {
			return nil
		}
	}
	if path == filepath.Join(".staging", id) {
		return errUnknownStage
	}
	return errUnknownTarget
}

func (l *importLock) checkTarget() error {
	if err := ensureStoreDir(l.root, l.product); err != nil {
		return err
	}
	if _, err := l.root.Lstat(filepath.Join(l.product, l.version)); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return httpx.Rejection("版本目标目录已存在，请管理员检查后处理，禁止覆盖")
	}
	return nil
}

func (l *importLock) stage(id string) error {
	if err := ensureStoreDir(l.root, ".staging"); err != nil {
		return err
	}
	path := filepath.Join(".staging", id)
	if err := l.root.Mkdir(path, 0700); err != nil {
		return err
	}
	marker, err := l.root.OpenFile(filepath.Join(path, l.marker(id)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return marker.Close()
}

func (l *importLock) verifyOwner(id string) error {
	owned, err := l.owns(id)
	if err != nil {
		return err
	}
	if !owned {
		return errImportLockLost
	}
	return nil
}

// Fence the filesystem handoff with the exact reservation and connection
// that performed phase one. A lost session cannot reconnect and publish.
func (l *importLock) publish(ctx context.Context, tx *sql.Tx, id string) error {
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM delivery_product_versions WHERE id=$1
  AND scope='platform' AND env_id='' AND format_version=2 AND status='importing'
  AND product=$2 AND version=$3 FOR UPDATE`, id, l.product, l.version).Scan(&current); err != nil {
		return err
	}
	if err := l.verifyOwner(id); err != nil {
		return err
	}
	if err := l.checkTarget(); err != nil {
		return err
	}
	stage := filepath.Join(".staging", id)
	if err := l.verifyDirectory(stage, id); err != nil {
		return err
	}
	if err := l.root.Rename(stage, filepath.Join(l.product, l.version)); err != nil {
		return fmt.Errorf("原子提交版本目录失败: %w", err)
	}
	return nil
}
