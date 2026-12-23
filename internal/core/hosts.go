package core

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"net"
	"strings"
	"time"

	"hiops/internal/proto"
)

const (
	joinAge    = 24 * time.Hour   // 接入命令有效一天，期间可以接任意多台
	onlineFor  = 60 * time.Second // 超过这么久没来问活就算离线
	seenPeriod = 5 * time.Second
)

// Host 是一台接入的机器。
type Host struct {
	ID        string      `json:"id"`
	Env       string      `json:"env"`
	Name      string      `json:"name"`
	IP        string      `json:"ip"`
	Facts     proto.Facts `json:"facts"`
	LastSeen  int64       `json:"lastSeen"`
	CreatedAt int64       `json:"createdAt"`
	Online    bool        `json:"online"`
	Deleted   bool        `json:"-"`
}

const hostColumns = "id, env, name, ip, facts, last_seen, created_at, deleted_at IS NOT NULL"

func scanHost(scan func(...any) error, h *Host) error {
	err := scan(&h.ID, &h.Env, &h.Name, &h.IP, jsonCol{&h.Facts}, &h.LastSeen, &h.CreatedAt, &h.Deleted)
	h.Online = !h.Deleted && now()-h.LastSeen < onlineFor.Milliseconds()
	return err
}

// Hosts 列出一个环境里的主机。
func (c *Core) Hosts(env string) ([]Host, error) {
	return list(c.db, scanHost, "SELECT "+hostColumns+" FROM hosts WHERE env = ? AND deleted_at IS NULL ORDER BY name, ip", env)
}

// AllHosts 是一个环境里的全部主机，删掉的也在内，看以前的安装时要用。
func (c *Core) AllHosts(env string) (map[string]Host, error) {
	all, err := list(c.db, scanHost, "SELECT "+hostColumns+" FROM hosts WHERE env = ?", env)
	out := map[string]Host{}
	for _, h := range all {
		out[h.ID] = h
	}
	return out, err
}

func getHost(q querier, id string) (*Host, error) {
	var h Host
	err := scanHost(q.QueryRow("SELECT "+hostColumns+" FROM hosts WHERE id = ?", id).Scan, &h)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("主机")
	}
	return &h, err
}

// JoinToken 给一个环境发接入口令。
func (c *Core) JoinToken(env, user string) (string, int64, error) {
	if _, err := c.env(env); err != nil {
		return "", 0, err
	}
	if _, err := c.db.Exec("DELETE FROM join_tokens WHERE expires_at < ?", now()); err != nil {
		return "", 0, err
	}
	token, expires := NewSecret(), now()+joinAge.Milliseconds()
	_, err := c.db.Exec("INSERT INTO join_tokens(token, env, created_by, expires_at) VALUES(?,?,?,?)", hash(token), env, user, expires)
	return token, expires, err
}

// CheckJoin 报告接入口令还能不能用。
func (c *Core) CheckJoin(token string) (env, user string, err error) {
	err = c.db.QueryRow("SELECT env, created_by FROM join_tokens WHERE token = ? AND expires_at > ?", hash(token), now()).Scan(&env, &user)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", Bad("接入命令已过期，请在“主机资产”页面重新复制")
	}
	return env, user, err
}

// Join 登记一台机器。同一环境里同名同地址的就是原来那台：沿用编号，换新口令，删过的恢复。
func (c *Core) Join(j proto.Join) (*proto.Joined, error) {
	env, user, err := c.CheckJoin(j.Token)
	if err != nil {
		return nil, err
	}
	j.Name = strings.TrimSpace(j.Name)
	if j.Name == "" || len(j.Name) > 100 {
		return nil, Bad("主机名 1 到 100 个字符")
	}
	if net.ParseIP(j.IP) == nil {
		return nil, Bad("%q 不是 IP 地址", j.IP)
	}
	secret := NewSecret()
	out := &proto.Joined{ID: NewID(), Secret: secret}
	if err := c.db.QueryRow(`INSERT INTO hosts(id, env, name, ip, secret, facts, last_seen, created_at) VALUES(?,?,?,?,?,?,0,?)
		ON CONFLICT(env, name, ip) DO UPDATE SET secret = excluded.secret, facts = excluded.facts, deleted_at = NULL RETURNING id`,
		out.ID, env, j.Name, j.IP, hash(secret), toJSON(j.Facts), now()).Scan(&out.ID); err != nil {
		return nil, err
	}
	if e, err := c.env(env); err == nil {
		out.Env = e.Name
	}
	c.Record(user, "接入主机", j.Name, j.IP)
	return out, nil
}

// HostBy 核对节点程序的身份。
func (c *Core) HostBy(credential string) (*Host, error) {
	id, secret, _ := strings.Cut(credential, ".")
	var stored string
	err := c.db.QueryRow("SELECT secret FROM hosts WHERE id = ? AND deleted_at IS NULL", id).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err != nil || subtle.ConstantTimeCompare([]byte(stored), []byte(hash(secret))) != 1 {
		return nil, &Error{Status: 401, Text: "平台不认识这台机器，可能已在平台上删除，请重新接入"}
	}
	return getHost(c.db, id)
}

// Seen 记下机器还在线，和它的最新情况。
func (c *Core) Seen(h *Host, facts proto.Facts) error {
	if now()-h.LastSeen < seenPeriod.Milliseconds() && toJSON(facts) == toJSON(h.Facts) {
		return nil
	}
	_, err := c.db.Exec("UPDATE hosts SET last_seen = ?, facts = ? WHERE id = ?", now(), toJSON(facts), h.ID)
	return err
}

// UpdateHost 改名字和脚本里用的地址，多网卡的机器可能要换一个地址。
func (c *Core) UpdateHost(id, name, ip string) (*Host, error) {
	h, err := getHost(c.db, id)
	if err != nil {
		return nil, err
	}
	name, ip = strings.TrimSpace(name), strings.TrimSpace(ip)
	if name == "" || len(name) > 100 {
		return nil, BadField("name", "主机名 1 到 100 个字符")
	}
	if net.ParseIP(ip) == nil {
		return nil, BadField("ip", "不是正确的 IP 地址")
	}
	res, err := c.db.Exec("UPDATE OR IGNORE hosts SET name = ?, ip = ? WHERE id = ?", name, ip, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, BadField("name", "已经有同名同地址的主机，删掉的也算")
	}
	h.Name, h.IP = name, ip
	return h, nil
}

// DeleteHost 不再管这台机器，只打标记，记录都留着。
func (c *Core) DeleteHost(id string) (*Host, error) {
	h, err := getHost(c.db, id)
	if err != nil {
		return nil, err
	}
	used, err := c.InstallsOn(id)
	if err != nil {
		return nil, err
	}
	if len(used) > 0 {
		return nil, Bad("%s 上还装着 %s，先卸载再删", h.Name, strings.Join(used, "、"))
	}
	_, err = c.db.Exec("UPDATE hosts SET deleted_at = ? WHERE id = ?", now(), id)
	c.changed()
	return h, err
}

// InstallsOn 列出这台机器上装着的，和最近一次执行用到它的（装到一半也算）。
func (c *Core) InstallsOn(host string) ([]string, error) {
	return list(c.db, func(scan func(...any) error, s *string) error { return scan(s) }, `
		SELECT i.name FROM installs i JOIN runs r ON r.id = (SELECT id FROM runs WHERE install_id = i.id ORDER BY created_at DESC, id LIMIT 1)
		WHERE i.removed_at IS NULL AND (instr(i.hosts, '"' || ?1 || '"') OR instr(r.hosts, '"' || ?1 || '"')) ORDER BY i.name`, host)
}
