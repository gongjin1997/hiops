package core

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/argon2"
)

// 三种角色，前面的包含后面的全部权限。
const (
	Admin    = "admin"    // 管理员：全部，包括用户和设置
	Operator = "operator" // 实施：接机器、加安装包、安装
	Viewer   = "viewer"   // 只读
)

// InitialUser 是第一次启动时建的账号。
const InitialUser = "admin"

const (
	defaultEnv   = "默认环境"
	sessionAge   = 12 * time.Hour
	maxFailures  = 5
	lockDuration = 15 * time.Minute
)

// User 是一个登录账号。
type User struct {
	ID         int64  `json:"id"`
	Username   string `json:"username"`
	Name       string `json:"name"`
	Role       string `json:"role"`
	MustChange bool   `json:"mustChange"`
	Disabled   bool   `json:"disabled"`
	CreatedAt  int64  `json:"createdAt"`
}

// Can 报告这个人有没有 role 这一级的权限。
func (u User) Can(role string) bool {
	rank := map[string]int{Viewer: 1, Operator: 2, Admin: 3}
	return rank[u.Role] >= rank[role]
}

// Env 是一个环境，例如测试、生产。主机和安装都属于一个环境。
type Env struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// InitialPasswordFile 存着初始密码，改过密码就删掉。
func (c *Core) InitialPasswordFile() string { return filepath.Join(c.Dir, "initial-password.txt") }

// seed 建好第一次用时必须有的东西：一个环境、一个管理员。
func (c *Core) seed() error {
	var users int
	if err := c.db.QueryRow("SELECT count(*) FROM users").Scan(&users); err != nil || users > 0 {
		return err
	}
	password := newPassword()
	if err := os.WriteFile(c.InitialPasswordFile(), []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	return c.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO envs(id, name, created_at) VALUES(?,?,?)", NewID(), defaultEnv, now()); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO users(username, name, password, role, must_change, created_at) VALUES(?,?,?,?,1,?)",
			InitialUser, "管理员", hashPassword(password), Admin, now())
		return err
	})
}

// newPassword 生成 16 位密码，去掉容易看错的字符。
func newPassword() string {
	const letters = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"
	for {
		b := make([]byte, 16)
		for i := range b {
			n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
			b[i] = letters[n.Int64()]
		}
		if checkPassword(string(b)) == nil {
			return string(b)
		}
	}
}

func checkPassword(p string) error {
	var upper, lower, digit, other int
	for _, r := range p {
		switch {
		case unicode.IsUpper(r):
			upper = 1
		case unicode.IsLower(r):
			lower = 1
		case unicode.IsDigit(r):
			digit = 1
		default:
			other = 1
		}
	}
	if len([]rune(p)) < 10 || len(p) > 200 || upper+lower+digit+other < 3 {
		return errors.New("密码至少 10 位，大写字母、小写字母、数字、符号里至少有三种")
	}
	return nil
}

const argonParams = "$argon2id$v=19$m=19456,t=2,p=1$"

func hashPassword(p string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	e := base64.RawStdEncoding
	return argonParams + e.EncodeToString(salt) + "$" + e.EncodeToString(argon2.IDKey([]byte(p), salt, 2, 19456, 1, 32))
}

func matchPassword(stored, p string) bool {
	salt, sum, ok := strings.Cut(strings.TrimPrefix(stored, argonParams), "$")
	e := base64.RawStdEncoding
	s, err1 := e.DecodeString(salt)
	want, err2 := e.DecodeString(sum)
	return ok && err1 == nil && err2 == nil &&
		subtle.ConstantTimeCompare(want, argon2.IDKey([]byte(p), s, 2, 19456, 1, 32)) == 1
}

// failures 记登录失败次数，只放内存，重启清零。键里带着密码的散列，重设密码以后锁定自然解除。
var failures = struct {
	sync.Mutex
	by map[string][]time.Time
}{by: map[string][]time.Time{}}

func locked(key string) bool {
	failures.Lock()
	defer failures.Unlock()
	recent := failures.by[key][:0]
	for _, t := range failures.by[key] {
		if time.Since(t) < lockDuration {
			recent = append(recent, t)
		}
	}
	failures.by[key] = recent
	return len(recent) >= maxFailures
}

const userColumns = "id, username, name, role, must_change, disabled, created_at"

func scanUser(scan func(...any) error, u *User) error {
	return scan(&u.ID, &u.Username, &u.Name, &u.Role, &u.MustChange, &u.Disabled, &u.CreatedAt)
}

// Login 核对密码，返回会话口令。
func (c *Core) Login(username, password string) (string, *User, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	var u User
	var stored string
	err := c.db.QueryRow("SELECT "+userColumns+", password FROM users WHERE username = ?", username).
		Scan(&u.ID, &u.Username, &u.Name, &u.Role, &u.MustChange, &u.Disabled, &u.CreatedAt, &stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", nil, err
	}
	key := username + " " + stored
	if locked(key) {
		return "", nil, Bad("密码连续输错 %d 次，这个账号锁定 %d 分钟", maxFailures, int(lockDuration.Minutes()))
	}
	if err != nil {
		hashPassword(password) // 花一样的时间，免得从快慢看出有没有这个账号
	}
	if err != nil || !matchPassword(stored, password) {
		failures.Lock()
		failures.by[key] = append(failures.by[key], time.Now())
		failures.Unlock()
		return "", nil, Bad("用户名或密码不对")
	}
	if u.Disabled {
		return "", nil, Bad("这个账号已停用，请找管理员")
	}
	failures.Lock()
	delete(failures.by, key)
	failures.Unlock()
	token := NewSecret()
	if _, err := c.db.Exec("DELETE FROM sessions WHERE expires_at < ?", now()); err != nil {
		return "", nil, err
	}
	_, err = c.db.Exec("INSERT INTO sessions(token, user_id, expires_at) VALUES(?,?,?)", hash(token), u.ID, now()+sessionAge.Milliseconds())
	return token, &u, err
}

// Session 按会话口令找人，用着就自动延长。没登录返回 nil。
func (c *Core) Session(token string) (*User, error) {
	if token == "" {
		return nil, nil
	}
	var u User
	var expires int64
	err := c.db.QueryRow(`SELECT u.id, username, name, role, must_change, disabled, created_at, expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id WHERE token = ? AND expires_at > ? AND NOT disabled`, hash(token), now()).
		Scan(&u.ID, &u.Username, &u.Name, &u.Role, &u.MustChange, &u.Disabled, &u.CreatedAt, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if fresh := now() + sessionAge.Milliseconds(); fresh-expires > 10*60*1000 {
		_, err = c.db.Exec("UPDATE sessions SET expires_at = ? WHERE token = ?", fresh, hash(token))
	}
	return &u, err
}

// Logout 作废会话。
func (c *Core) Logout(token string) error {
	_, err := c.db.Exec("DELETE FROM sessions WHERE token = ?", hash(token))
	return err
}

// ChangePassword 改自己的密码，其他地方的登录全部退出。
func (c *Core) ChangePassword(u *User, old, password, keep string) error {
	var stored string
	if err := c.db.QueryRow("SELECT password FROM users WHERE id = ?", u.ID).Scan(&stored); err != nil {
		return err
	}
	if !matchPassword(stored, old) {
		return BadField("old", "原密码不对")
	}
	if old == password {
		return BadField("password", "新密码不能和原密码一样")
	}
	if err := checkPassword(password); err != nil {
		return BadField("password", "%s", err)
	}
	if err := c.setPassword(u.ID, password, false, hash(keep)); err != nil {
		return err
	}
	if u.Username == InitialUser {
		os.Remove(c.InitialPasswordFile())
	}
	return nil
}

func (c *Core) setPassword(id int64, password string, mustChange bool, keep string) error {
	return c.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE users SET password = ?, must_change = ? WHERE id = ?", hashPassword(password), mustChange, id); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM sessions WHERE user_id = ? AND token <> ?", id, keep)
		return err
	})
}

// Users 列出全部账号。
func (c *Core) Users() ([]User, error) {
	return list(c.db, scanUser, "SELECT "+userColumns+" FROM users ORDER BY id")
}

func (c *Core) user(id int64) (*User, error) {
	var u User
	err := scanUser(c.db.QueryRow("SELECT "+userColumns+" FROM users WHERE id = ?", id).Scan, &u)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("用户")
	}
	return &u, err
}

var usernamePattern = regexp.MustCompile(`^[a-z][a-z0-9._-]{1,31}$`)

func validRole(role string) error {
	if role != Admin && role != Operator && role != Viewer {
		return BadField("role", "选一个角色")
	}
	return nil
}

// AddUser 建账号，返回只显示一次的临时密码。
func (c *Core) AddUser(username, name, role string) (string, error) {
	username, name = strings.ToLower(strings.TrimSpace(username)), strings.TrimSpace(name)
	if !usernamePattern.MatchString(username) {
		return "", BadField("username", "用户名用小写字母、数字和 . _ -，以字母开头，2 到 32 位")
	}
	if err := validRole(role); err != nil {
		return "", err
	}
	if name == "" {
		name = username
	}
	password := newPassword()
	res, err := c.db.Exec("INSERT INTO users(username, name, password, role, must_change, created_at) VALUES(?,?,?,?,1,?) ON CONFLICT DO NOTHING",
		username, name, hashPassword(password), role, now())
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "", BadField("username", "用户名 %s 已经有了", username)
	}
	return password, nil
}

// UpdateUser 改名字、角色或停用。最后一个管理员不能动。
func (c *Core) UpdateUser(id int64, name, role string, disabled bool) (*User, error) {
	u, err := c.user(id)
	if err != nil {
		return nil, err
	}
	if err := validRole(role); err != nil {
		return nil, err
	}
	if u.Role == Admin && (role != Admin || disabled) {
		var others int
		if err := c.db.QueryRow("SELECT count(*) FROM users WHERE role = ? AND NOT disabled AND id <> ?", Admin, id).Scan(&others); err != nil {
			return nil, err
		}
		if others == 0 {
			return nil, Bad("至少要留一个能用的管理员")
		}
	}
	if name = strings.TrimSpace(name); name == "" {
		name = u.Username
	}
	if _, err := c.db.Exec("UPDATE users SET name = ?, role = ?, disabled = ? WHERE id = ?", name, role, disabled, id); err != nil {
		return nil, err
	}
	if disabled {
		if _, err := c.db.Exec("DELETE FROM sessions WHERE user_id = ?", id); err != nil {
			return nil, err
		}
	}
	return c.user(id)
}

// ResetPassword 重设密码，返回只显示一次的临时密码。
func (c *Core) ResetPassword(id int64) (*User, string, error) {
	u, err := c.user(id)
	if err != nil {
		return nil, "", err
	}
	password := newPassword()
	return u, password, c.setPassword(id, password, true, "")
}

// ResetOffline 给命令行用：忘了管理员密码时在服务器上重设，平台开着也行。
func ResetOffline(dir, username string) (string, error) {
	file := filepath.Join(dir, "hiops.db")
	if _, err := os.Stat(file); err != nil {
		return "", fmt.Errorf("%s 不是平台的数据目录，用 --data 指定", dir)
	}
	db, err := openDB(file)
	if err != nil {
		return "", err
	}
	defer db.Close()
	c := &Core{Dir: dir, db: db}
	var id int64
	err = db.QueryRow("SELECT id FROM users WHERE username = ?", strings.ToLower(username)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("没有用户 %s", username)
	}
	if err != nil {
		return "", err
	}
	_, password, err := c.ResetPassword(id)
	return password, err
}

// Settings 是全平台的设置。
type Settings struct {
	Site     string `json:"site"`     // 现场名称，显示在页面顶上和导出的清单里
	Timezone string `json:"timezone"` // 页面上的时间按这个时区显示
}

// Settings 读设置。
func (c *Core) Settings() (Settings, error) {
	s := Settings{Timezone: "Asia/Shanghai"}
	rows, err := list(c.db, func(scan func(...any) error, kv *[2]string) error { return scan(&kv[0], &kv[1]) }, "SELECT key, value FROM settings")
	for _, kv := range rows {
		switch kv[0] {
		case "site":
			s.Site = kv[1]
		case "timezone":
			s.Timezone = kv[1]
		}
	}
	return s, err
}

// SaveSettings 存设置。
func (c *Core) SaveSettings(s Settings) error {
	if _, err := time.LoadLocation(s.Timezone); err != nil || s.Timezone == "" {
		return BadField("timezone", "没有这个时区")
	}
	return c.tx(func(tx *sql.Tx) error {
		for k, v := range map[string]string{"site": strings.TrimSpace(s.Site), "timezone": s.Timezone} {
			if _, err := tx.Exec("INSERT INTO settings(key, value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", k, v); err != nil {
				return err
			}
		}
		return nil
	})
}

// Envs 列出环境，先建的在前。
func (c *Core) Envs() ([]Env, error) {
	return list(c.db, func(scan func(...any) error, e *Env) error { return scan(&e.ID, &e.Name) },
		"SELECT id, name FROM envs ORDER BY created_at, id")
}

func (c *Core) env(id string) (*Env, error) {
	var e Env
	err := c.db.QueryRow("SELECT id, name FROM envs WHERE id = ?", id).Scan(&e.ID, &e.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("环境")
	}
	return &e, err
}

// SaveEnv 新建（id 为空）或改名。
func (c *Core) SaveEnv(id, name string) (*Env, error) {
	if name = strings.TrimSpace(name); name == "" || len([]rune(name)) > 30 {
		return nil, BadField("name", "环境名称 1 到 30 个字")
	}
	var used int
	if err := c.db.QueryRow("SELECT count(*) FROM envs WHERE name = ? AND id <> ?", name, id).Scan(&used); err != nil {
		return nil, err
	}
	if used > 0 {
		return nil, BadField("name", "已经有叫“%s”的环境", name)
	}
	if id == "" {
		id = NewID()
		_, err := c.db.Exec("INSERT INTO envs(id, name, created_at) VALUES(?,?,?)", id, name, now())
		return &Env{id, name}, err
	}
	if _, err := c.env(id); err != nil {
		return nil, err
	}
	_, err := c.db.Exec("UPDATE envs SET name = ? WHERE id = ?", name, id)
	return &Env{id, name}, err
}

// DeleteEnv 删掉没用过的环境。
func (c *Core) DeleteEnv(id string) (*Env, error) {
	e, err := c.env(id)
	if err != nil {
		return nil, err
	}
	var used, envs int
	if err := c.db.QueryRow(`SELECT (SELECT count(*) FROM hosts WHERE env = ?1) + (SELECT count(*) FROM installs WHERE env = ?1),
		(SELECT count(*) FROM envs)`, id).Scan(&used, &envs); err != nil {
		return nil, err
	}
	if used > 0 {
		return nil, Bad("“%s”里有过主机或安装，删掉会丢记录，不能删", e.Name)
	}
	if envs == 1 {
		return nil, Bad("至少要留一个环境")
	}
	return e, c.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM join_tokens WHERE env = ?", id); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM envs WHERE id = ?", id)
		return err
	})
}
