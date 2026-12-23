// Package core 是平台的核心：主机、安装包库、安装和执行，都存在一个数据目录里。
package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "time/tzdata" // 有的服务器没装时区数据

	_ "modernc.org/sqlite" // 内嵌数据库，不用另外装
)

// Core 管一个数据目录。
type Core struct {
	Dir  string
	db   *sql.DB
	aead cipher.AEAD
	lock *os.File

	mu     sync.Mutex // 改执行状态时独占
	wakeMu sync.Mutex
	wake   chan struct{}
}

// Error 是要给用户看的错误。Field 指到表单里的哪一项，Code 给程序认。
type Error struct {
	Status int
	Text   string
	Field  string
	Code   string
}

func (e *Error) Error() string { return e.Text }

// Bad 是“填得不对”或“现在不能这样做”。
func Bad(format string, a ...any) error {
	return &Error{Status: http.StatusBadRequest, Text: fmt.Sprintf(format, a...)}
}

// BadField 同 Bad，并指出是哪一项。
func BadField(field, format string, a ...any) error {
	return &Error{Status: http.StatusBadRequest, Text: fmt.Sprintf(format, a...), Field: field}
}

func missing(what string) error {
	return &Error{Status: http.StatusNotFound, Text: "没有这个" + what + "，可能已经删掉了"}
}

// 建表语句，按顺序执行，执行到第几条记在 user_version 里。只往后加，不改已有的。
var schema = []string{`
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL) STRICT;
CREATE TABLE users (
  id INTEGER PRIMARY KEY, username TEXT NOT NULL UNIQUE COLLATE NOCASE, name TEXT NOT NULL,
  password TEXT NOT NULL, role TEXT NOT NULL, must_change INTEGER NOT NULL, disabled INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL) STRICT;
CREATE TABLE sessions (
  token TEXT PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), expires_at INTEGER NOT NULL) STRICT;
CREATE TABLE envs (id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL) STRICT;
CREATE TABLE join_tokens (
  token TEXT PRIMARY KEY, env TEXT NOT NULL REFERENCES envs(id), created_by TEXT NOT NULL, expires_at INTEGER NOT NULL) STRICT;
CREATE TABLE hosts (
  id TEXT PRIMARY KEY, env TEXT NOT NULL REFERENCES envs(id), name TEXT NOT NULL, ip TEXT NOT NULL, secret TEXT NOT NULL,
  facts TEXT NOT NULL, last_seen INTEGER NOT NULL, created_at INTEGER NOT NULL, deleted_at INTEGER) STRICT;
CREATE UNIQUE INDEX hosts_identity ON hosts(env, name, ip);
CREATE TABLE packages (
  name TEXT NOT NULL, version TEXT NOT NULL, digest TEXT NOT NULL, spec TEXT NOT NULL, files TEXT NOT NULL, size INTEGER NOT NULL,
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY (name, version)) STRICT;
CREATE TABLE installs (
  id TEXT PRIMARY KEY, env TEXT NOT NULL REFERENCES envs(id), name TEXT NOT NULL, package TEXT NOT NULL,
  version TEXT NOT NULL, hosts TEXT NOT NULL, params BLOB NOT NULL, vars BLOB NOT NULL, sources TEXT NOT NULL,
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, removed_at INTEGER) STRICT;
CREATE UNIQUE INDEX installs_name ON installs(env, name) WHERE removed_at IS NULL;
CREATE TABLE runs (
  id TEXT PRIMARY KEY, install_id TEXT NOT NULL REFERENCES installs(id), action TEXT NOT NULL,
  version TEXT NOT NULL, old_version TEXT NOT NULL, hosts TEXT NOT NULL, removed TEXT NOT NULL, params BLOB NOT NULL,
  sources TEXT NOT NULL, steps TEXT NOT NULL,
  status TEXT NOT NULL, created_by TEXT NOT NULL, created_at INTEGER NOT NULL, finished_at INTEGER) STRICT;
CREATE INDEX runs_install ON runs(install_id, created_at);
CREATE TABLE tasks (
  id INTEGER PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id), step INTEGER NOT NULL, host_id TEXT NOT NULL REFERENCES hosts(id),
  role TEXT NOT NULL, status TEXT NOT NULL, attempt INTEGER NOT NULL DEFAULT 1, error TEXT NOT NULL DEFAULT '', outputs BLOB,
  started_at INTEGER, finished_at INTEGER) STRICT;
CREATE INDEX tasks_run ON tasks(run_id, step);
CREATE INDEX tasks_host ON tasks(host_id, status);
CREATE TABLE events (
  id INTEGER PRIMARY KEY, at INTEGER NOT NULL, user TEXT NOT NULL, action TEXT NOT NULL, target TEXT NOT NULL, detail TEXT NOT NULL) STRICT;
`, `
DROP INDEX hosts_identity;
CREATE UNIQUE INDEX hosts_identity ON hosts(env, name, ip) WHERE deleted_at IS NULL;
`, `
ALTER TABLE envs ADD COLUMN deleted_at INTEGER;
DROP TABLE join_tokens;
CREATE TABLE join_tokens (
  token TEXT PRIMARY KEY, env TEXT NOT NULL REFERENCES envs(id), created_by TEXT NOT NULL, sealed BLOB NOT NULL, UNIQUE (env, created_by)) STRICT;
`}

// Open 打开数据目录，第一次用时建好里面的东西。
func Open(dir string) (*Core, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for _, sub := range []string{"", "blobs", "logs", "tmp", "import"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return nil, fmt.Errorf("建不了数据目录：%w", err)
		}
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("数据目录不能写：%w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("数据目录 %s 正被另一个平台进程使用，先停掉那一个", dir)
	}
	c := &Core{Dir: dir, lock: lock, wake: make(chan struct{})}
	if err := c.open(); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Core) open() error {
	key, err := c.secretKey()
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	if c.aead, err = cipher.NewGCM(block); err != nil {
		return err
	}
	if c.db, err = openDB(filepath.Join(c.Dir, "hiops.db")); err != nil {
		return err
	}
	var version int
	if err := c.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("数据库打不开：%w", err)
	}
	if version > len(schema) {
		return errors.New("数据目录是更新版本的平台建的，请用新版本的程序打开")
	}
	if version > 0 && version < len(schema) {
		// 改表之前留一份，新版本不好用时能换回旧程序。
		backup := filepath.Join(c.Dir, fmt.Sprintf("hiops.db.before-%d", len(schema)))
		os.Remove(backup)
		if _, err := c.db.Exec("VACUUM INTO ?", backup); err != nil {
			return fmt.Errorf("升级前备份数据库失败：%w", err)
		}
	}
	for i := version; i < len(schema); i++ {
		if err := c.tx(func(tx *sql.Tx) error {
			if _, err := tx.Exec(schema[i]); err != nil {
				return err
			}
			_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", i+1))
			return err
		}); err != nil {
			return fmt.Errorf("建表失败：%w", err)
		}
	}
	os.RemoveAll(filepath.Join(c.Dir, "tmp"))
	if err := os.MkdirAll(filepath.Join(c.Dir, "tmp"), 0o700); err != nil {
		return err
	}
	return c.seed()
}

// openDB 只用一个连接：写入天然排队，不会出现“数据库被锁”。代价是查询结果要先取完再做下一次查询。
func openDB(file string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+file+
		"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

// Close 关掉数据库，放开数据目录。
func (c *Core) Close() {
	if c.db != nil {
		c.db.Close()
	}
	c.lock.Close()
}

func (c *Core) secretKey() ([]byte, error) {
	file := filepath.Join(c.Dir, "secret.key")
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		if _, err := os.Stat(filepath.Join(c.Dir, "hiops.db")); err == nil {
			return nil, errors.New("数据目录里有数据库却没有 secret.key，存着的密码解不开。请从备份里把 secret.key 一起恢复")
		}
		key := make([]byte, 32)
		rand.Read(key)
		return key, os.WriteFile(file, []byte(hex.EncodeToString(key)+"\n"), 0o600)
	}
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(key) != 32 {
		return nil, errors.New("secret.key 内容不对，请从备份里恢复")
	}
	return key, nil
}

// seal 加密存放可能含密码的内容。
func (c *Core) seal(v any) []byte {
	plain, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	nonce := make([]byte, c.aead.NonceSize())
	rand.Read(nonce)
	return c.aead.Seal(nonce, nonce, plain, nil)
}

func (c *Core) unseal(data []byte, v any) error {
	if len(data) == 0 {
		return nil
	}
	n := c.aead.NonceSize()
	if len(data) < n {
		return errors.New("加密内容不完整")
	}
	plain, err := c.aead.Open(nil, data[:n], data[n:], nil)
	if err != nil {
		return errors.New("加密内容解不开，secret.key 和数据库不是一套")
	}
	return json.Unmarshal(plain, v)
}

func (c *Core) tx(f func(*sql.Tx) error) error {
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
	Exec(string, ...any) (sql.Result, error)
}

// list 取完全部结果再返回，免得占着唯一的连接。
func list[T any](q querier, scan func(func(...any) error, *T) error, query string, args ...any) ([]T, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var v T
		if err := scan(rows.Scan, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func toJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// jsonCol 让一列 JSON 直接读进结构。
type jsonCol struct{ to any }

func (j jsonCol) Scan(src any) error {
	switch v := src.(type) {
	case string:
		return json.Unmarshal([]byte(v), j.to)
	case []byte:
		return json.Unmarshal(v, j.to)
	case nil:
		return nil
	}
	return fmt.Errorf("读不了 %T", src)
}

var now = func() int64 { return time.Now().UnixMilli() }

const idLetters = "abcdefghijkmnpqrstuvwxyz23456789"

// NewID 生成短编号，用在地址和目录名里。
func NewID() string {
	b := make([]byte, 10)
	rand.Read(b)
	for i := range b {
		b[i] = idLetters[int(b[i])%len(idLetters)]
	}
	return string(b)
}

// NewSecret 生成口令。
func NewSecret() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// changed 叫醒所有在等的节点请求。
func (c *Core) changed() {
	c.wakeMu.Lock()
	close(c.wake)
	c.wake = make(chan struct{})
	c.wakeMu.Unlock()
}

// Wait 返回下一次变化时会关闭的通道。
func (c *Core) Wait() <-chan struct{} {
	c.wakeMu.Lock()
	defer c.wakeMu.Unlock()
	return c.wake
}

// Event 是一条操作记录。
type Event struct {
	ID     int64  `json:"id"`
	At     int64  `json:"at"`
	User   string `json:"user"`
	Action string `json:"action"`
	Target string `json:"target"`
	Detail string `json:"detail"`
}

// Platform 是平台自己做的事记在谁名下。
const Platform = "平台"

// Record 记一条操作。记不下来只写日志，不挡住操作本身。
func (c *Core) Record(user, action, target, detail string) {
	record(c.db, user, action, target, detail)
}

func record(q querier, user, action, target, detail string) {
	if _, err := q.Exec("INSERT INTO events(at, user, action, target, detail) VALUES(?,?,?,?,?)", now(), user, action, target, detail); err != nil {
		log.Printf("操作记录没存上：%v", err)
	}
}

// Events 从新到旧列操作记录，before 是上一页最后一条的编号，0 表示从头。
func (c *Core) Events(search string, before int64, limit int) ([]Event, error) {
	like := "%" + strings.NewReplacer("%", `\%`, "_", `\_`, `\`, `\\`).Replace(search) + "%"
	return list(c.db, func(scan func(...any) error, e *Event) error {
		return scan(&e.ID, &e.At, &e.User, &e.Action, &e.Target, &e.Detail)
	}, `SELECT id, at, user, action, target, detail FROM events
		WHERE (? = 0 OR id < ?) AND (user LIKE ? ESCAPE '\' OR action LIKE ? ESCAPE '\' OR target LIKE ? ESCAPE '\' OR detail LIKE ? ESCAPE '\')
		ORDER BY id DESC LIMIT ?`, before, before, like, like, like, like, limit)
}
