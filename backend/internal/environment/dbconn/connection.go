// Package dbconn resolves a saved PostgreSQL target only within its owning
// environment. Clients and execution records use its name, never a DSN.
package dbconn

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/deploy/sqlstep"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/outbound"

	"github.com/lib/pq"
)

const Schema = `
CREATE TABLE IF NOT EXISTS env_database_connections (
 id text PRIMARY KEY,
 env_id text NOT NULL REFERENCES env_environments(id) ON DELETE CASCADE,
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 128 AND btrim(name)=name),
 dbname text NOT NULL,
 sealed bytea NOT NULL CHECK(octet_length(sealed)>0),
 revision bigint NOT NULL CHECK(revision>0),
 last_test jsonb,
 updated_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS env_database_connections_name_idx
 ON env_database_connections(env_id,lower(name));
`

type Setting struct {
	Key   string `json:"key" label:"连接参数" required:"true"`
	Value string `json:"value" label:"参数值" required:"true"`
}

type Config struct {
	Host     string    `json:"host" label:"地址" required:"true"`
	Port     int       `json:"port" label:"端口" required:"true"`
	Username string    `json:"username" label:"账号" required:"true"`
	Settings []Setting `json:"settings" label:"高级设置"`
}

type DatabaseConnectionTest struct {
	Status    string    `json:"status" enum:"success,failed" required:"true"`
	Time      time.Time `json:"time" required:"true"`
	RequestID string    `json:"requestId" required:"true"`
	Message   string    `json:"message" required:"true"`
	Revision  int64     `json:"revision" required:"true"`
}

type Connection struct {
	LastTest              *DatabaseConnectionTest
	ID, Env, Name, DBName string
	Revision              int64
	Config                Config
	password              string
}

var (
	ErrUnavailable = errors.New("无法读取本环境数据库连接，请核对登记信息和凭据密钥")
	hostLabel      = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	schemaName     = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]{0,62}$`)
)

func ValidName(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && utf8.RuneCountInString(name) <= 128 &&
		!strings.Contains(name, "${") && strings.IndexFunc(name, unicode.IsControl) < 0
}

func validHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == ""
	}
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func (c *Connection) Validate(ctx context.Context, f *httpx.FieldErrors) {
	if !ValidName(c.Name) {
		f.Add("name", "请填写 1 至 128 个字符的连接名称，不支持变量和控制字符")
	}
	if !validHost(c.Config.Host) {
		f.Add("host", "请填写主机名或 IP 地址，不包含协议、端口或路径")
	}
	if c.Config.Port < 1 || c.Config.Port > 65535 {
		f.Add("port", "端口应在 1 到 65535 之间")
	}
	if c.DBName == "" || len(c.DBName) > 63 || strings.ContainsAny(c.DBName, "/\\") || strings.IndexFunc(c.DBName, unicode.IsControl) >= 0 {
		f.Add("dbname", "请填写有效库名，最多 63 字节")
	}
	if u := c.Config.Username; u == "" || len(u) > 63 || strings.IndexFunc(u, unicode.IsControl) >= 0 {
		f.Add("username", "请填写有效账号，最多 63 字节")
	}
	seen := map[string]bool{}
	for i := range c.Config.Settings {
		opt := &c.Config.Settings[i]
		k := strings.ToLower(strings.TrimSpace(opt.Key))
		v := strings.TrimSpace(opt.Value)
		field := fmt.Sprintf("settings[%d].", i)
		if seen[k] {
			f.Add(field+"key", "连接参数不能重复")
			continue
		}
		seen[k] = true
		switch k {
		case "sslmode":
			v = strings.ToLower(v)
			switch v {
			case "verify-full", "verify-ca", "require", "disable":
			default:
				f.Add(field+"value", "请选择支持的 SSL 模式")
			}
		case "connect_timeout":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 30 {
				f.Add(field+"value", "连接超时须为 1 到 30 秒的整数")
			}
			v = strconv.Itoa(n)
		case "currentschema":
			k = "currentSchema"
			if !schemaName.MatchString(v) {
				f.Add(field+"value", "请填写单个有效的数据库模式名")
			}
		default:
			f.Add(field+"key", "仅支持 sslmode、connect_timeout 和 currentSchema，不能覆盖连接或安全设置")
		}
		opt.Key, opt.Value = k, v
	}
	if f.Any() {
		return
	}
	// Use an endpoint only for DNS/IP validation. Do not make an HTTP call or
	// register an environment address as a platform-wide exception.
	saveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := outbound.CheckPurposeURLForSave(saveCtx, purpose, "https://"+c.endpoint()); err != nil {
		f.Add("host", "地址未通过出站策略校验，请核对环境网络与平台白名单")
	}
}

func (c Connection) tlsMode() string {
	for _, opt := range c.Config.Settings {
		if opt.Key == "sslmode" {
			return opt.Value
		}
	}
	return "verify-full"
}

func (c Connection) endpoint() string {
	return net.JoinHostPort(c.Config.Host, strconv.Itoa(c.Config.Port))
}

// CredentialBinding authenticates the exact registered row during normal
// lookup, rotation and verification. It includes metadata and must not be logged.
func (c Connection) CredentialBinding() string {
	b, _ := json.Marshal([]string{"database-connection", c.Env, c.ID, c.Name, c.DBName, strconv.FormatInt(c.Revision, 10)})
	return string(b)
}

type credential struct {
	Config   Config
	Password string
}

func (c *Connection) Seal(key, password string, previous *Connection) ([]byte, error) {
	if strings.TrimSpace(password) == "" {
		if previous == nil || previous.Env != c.Env || previous.ID != c.ID {
			return nil, ErrUnavailable
		}
		password = previous.password
	}
	raw, err := json.Marshal(credential{c.Config, password})
	if err != nil {
		return nil, ErrUnavailable
	}
	return keyring.SealBytes(key, c.CredentialBinding(), raw)
}

type Querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const connectionColumns = "id,name,dbname,revision,sealed,last_test"

// Lookup uses an exact name for runtime references or an opaque ID for management.
func Lookup(ctx context.Context, db Querier, key, env, id, name string) (Connection, error) {
	if env == "" || (id == "") == (name == "") {
		return Connection{Env: env}, sql.ErrNoRows
	}
	row := db.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM env_database_connections
 WHERE env_id=$1 AND (($2<>'' AND id=$2) OR ($3<>'' AND name=$3))`, env, id, name)
	return scanConnection(row, key, env)
}

// LookupNames resolves only the registrations requested by a precheck in
// its input snapshot. Absent names are missing entries, not query failures.
func LookupNames(ctx context.Context, tx *sql.Tx, key, env string, names []string) (map[string]Connection, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if env == "" {
		return nil, ErrUnavailable
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+connectionColumns+` FROM env_database_connections
 WHERE env_id=$1 AND name=ANY($2::text[])`, env, pq.Array(names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	connections := make(map[string]Connection, len(names))
	for rows.Next() {
		c, err := scanConnection(rows, key, env)
		if err != nil {
			return nil, err
		}
		connections[c.Name] = c
	}
	return connections, rows.Err()
}

func scanConnection(row interface{ Scan(...any) error }, key, env string) (Connection, error) {
	c := Connection{Env: env}
	var sealed, last []byte
	if err := row.Scan(&c.ID, &c.Name, &c.DBName, &c.Revision, &sealed, &last); err != nil {
		return c, err
	}
	if last != nil && json.Unmarshal(last, &c.LastTest) != nil {
		return c, ErrUnavailable
	}
	clear, err := keyring.OpenBytes(key, c.CredentialBinding(), sealed)
	var secret credential
	if err != nil || json.Unmarshal(clear, &secret) != nil || secret.Password == "" {
		return c, ErrUnavailable
	}
	c.Config, c.password = secret.Config, secret.Password
	return c, nil
}

var purpose = outbound.Purpose{Name: "deploy-sqltool"}

type dialer struct{ ctx context.Context }

func (d dialer) Dial(network, addr string) (net.Conn, error) {
	return d.DialTimeout(network, addr, 10*time.Second)
}
func (d dialer) DialTimeout(network, addr string, t time.Duration) (net.Conn, error) {
	return outbound.DialContext(nil, purpose, t)(d.ctx, network, addr)
}
func (d dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return outbound.DialContext(nil, purpose, 10*time.Second)(ctx, network, addr)
}

// Open constructs the target only in memory. Keep user-provided credentials
// and the database name out of the JDBC decoder and out of all error paths.
func (c Connection) Open(ctx context.Context) (*sql.DB, error) {
	q := url.Values{}
	for _, opt := range c.Config.Settings {
		q.Set(opt.Key, opt.Value)
	}
	raw, err := sqlstep.TargetDSN("postgres://"+c.endpoint()+"/postgres?"+q.Encode(), c.Config.Username, c.password)
	if err != nil {
		return nil, ErrUnavailable
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, ErrUnavailable
	}
	u.Path = "/" + c.DBName
	connector, err := pq.NewConnector(u.String())
	if err != nil {
		return nil, ErrUnavailable
	}
	connector.Dialer(dialer{ctx})
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	return db, nil
}

func (c Connection) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	db, err := c.Open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		if errors.Is(err, outbound.ErrDenied) {
			return outbound.ErrDenied
		}
		return ErrUnavailable
	}
	return nil
}
