package version

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"hiops/internal/httpx"
)

const (
	errImportBusy     = httpx.Rejection("正在引入中，请勿重复提交")
	errImportLockLost = httpx.Rejection("版本引入已失去制品库锁")
)

// A session lock spans both commits without holding a transaction over a
// potentially long copy. A second lock in the store covers shared directories
// (including different databases) even when the PostgreSQL session dies.
// Never unlink the lock file: another opener could then lock a different inode.
type importLock struct {
	conn             *sql.Conn
	key              int64
	scope            string
	root             *os.Root
	file             *os.File
	product, version string
}

func (s *Service) lockImport(ctx context.Context, base, product, ver string) (*importLock, error) {
	if !versionStrPattern.MatchString(product) || !versionStrPattern.MatchString(ver) {
		return nil, errors.New("版本库产品标识或版本号无效")
	}
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	l := &importLock{conn: conn, product: product, version: ver}
	var locked bool
	err = conn.QueryRowContext(ctx, `WITH platform AS (
  SELECT oid::text || '_' || 'delivery_product_versions'::regclass::oid::text AS scope
  FROM pg_database WHERE datname=current_database()
), locks AS (
  SELECT scope, hashtextextended('hiops:version:' || scope || ':' || $1, 0) AS k FROM platform
) SELECT scope, k, pg_try_advisory_lock(k) FROM locks`,
		product+"@"+ver).Scan(&l.scope, &l.key, &locked)
	if err != nil {
		// A cancellation can lose the reply after the server took the lock.
		discardSession(conn)
		return nil, err
	}
	if !locked {
		conn.Close()
		return nil, errImportBusy
	}
	if err = l.lockStore(base); err != nil {
		l.close()
		return nil, storeError(err)
	}
	return l, nil
}

// storeError explains a failure to write the artifact store. A reason already
// written for the user stays as it is.
func storeError(err error) error {
	if _, ok := errors.AsType[httpx.Rejection](err); ok {
		return err
	}
	reason := httpx.Rejection("版本制品库目录（software.package_root）写入失败，请确认平台进程有权限写入")
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		reason = "版本制品库目录（software.package_root）所在磁盘空间不足"
	}
	return fmt.Errorf("%w: %w", reason, err)
}

func discardSession(conn *sql.Conn) {
	// Conn.Close alone would put a possibly locked session back in the pool.
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}

func (l *importLock) close() {
	if l.conn == nil {
		return
	}
	if l.file != nil {
		l.file.Close()
	}
	if l.root != nil {
		l.root.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var unlocked bool
	if err := l.conn.QueryRowContext(ctx, "SELECT pg_advisory_unlock($1)", l.key).Scan(&unlocked); err != nil || !unlocked {
		discardSession(l.conn)
	}
	l.conn.Close()
	l.conn = nil
}

func (l *importLock) lockStore(base string) error {
	if err := os.MkdirAll(base, 0700); err != nil {
		return err
	}
	store, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer store.Close()
	if err = ensureStoreDir(store, "versions"); err != nil {
		return err
	}
	l.root, err = store.OpenRoot("versions")
	if err != nil {
		return err
	}
	if err = ensureStoreDir(l.root, ".locks"); err != nil {
		return err
	}
	l.file, err = l.root.OpenFile(l.lockName(), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	return l.checkStore()
}

func ensureStoreDir(root *os.Root, path string) error {
	if err := root.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	fi, err := root.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return httpx.Rejectf("版本制品库里的 %s 不是普通目录，请管理员检查", path)
	}
	return nil
}

func (l *importLock) lockName() string {
	return filepath.Join(".locks", l.product+"@"+l.version)
}

func (l *importLock) checkStore() error {
	if err := syscall.Flock(int(l.file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return errImportBusy
		}
		return err
	}
	info, err := l.file.Stat()
	if err != nil {
		return err
	}
	current, err := l.root.Lstat(l.lockName())
	if errors.Is(err, os.ErrNotExist) {
		return errImportLockLost
	}
	if err != nil {
		return httpx.Rejection("无法核实版本引入锁，请管理员检查制品库后再试。")
	}
	if !info.Mode().IsRegular() || !os.SameFile(info, current) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errImportLockLost
	}
	return nil
}

// Scope by the actual database and platform table, including when a second
// schema was populated from a snapshot with identical version IDs.
func (l *importLock) marker(id string) string {
	return ".hiops_import_" + l.scope + "_" + id
}

// Record the generation before publishing the importing row. A crash even
// before stage creation or after removing all files remains recoverable.
func (l *importLock) claim(id string) error {
	if err := l.checkStore(); err != nil {
		return err
	}
	owner := l.marker(id)
	if _, err := l.file.WriteAt([]byte(owner), 0); err != nil {
		return err
	}
	if err := l.file.Truncate(int64(len(owner))); err != nil {
		return err
	}
	return l.file.Sync()
}

func (l *importLock) owns(id string) (bool, error) {
	if err := l.checkStore(); err != nil {
		return false, err
	}
	owner := l.marker(id)
	b, err := io.ReadAll(io.NewSectionReader(l.file, 0, int64(len(owner)+1)))
	return string(b) == owner, err
}
