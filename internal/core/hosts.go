package core

import (
	"cmp"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net"
	"slices"
	"strings"
	"time"
	"unicode"

	"hiops/internal/proto"
)

const (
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

// AllHosts 是全部主机。删掉的、换到别的环境的也在内，看以前的安装时要用。
func (c *Core) AllHosts() (map[string]Host, error) {
	all, err := list(c.db, scanHost, "SELECT "+hostColumns+" FROM hosts")
	out := map[string]Host{}
	for _, h := range all {
		out[h.ID] = h
	}
	return out, err
}

// Host 取一台还在管的主机。
func (c *Core) Host(id string) (*Host, error) {
	h, err := getHost(c.db, id)
	if err == nil && h.Deleted {
		return nil, missing("主机")
	}
	return h, err
}

func getHost(q querier, id string) (*Host, error) {
	var h Host
	err := scanHost(q.QueryRow("SELECT "+hostColumns+" FROM hosts WHERE id = ?", id).Scan, &h)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("主机")
	}
	return &h, err
}

// JoinToken 是一个人接机器到一个环境用的口令，一直是同一个：接入命令抄下来以后还能用。
func (c *Core) JoinToken(env, user string) (string, error) {
	if _, err := c.env(env); err != nil {
		return "", err
	}
	token := NewSecret()[:32]
	if _, err := c.db.Exec("INSERT INTO join_tokens(token, env, created_by, sealed) VALUES(?,?,?,?) ON CONFLICT DO NOTHING", hash(token), env, user, c.seal(token)); err != nil {
		return "", err
	}
	var sealed []byte
	if err := c.db.QueryRow("SELECT sealed FROM join_tokens WHERE env = ? AND created_by = ?", env, user).Scan(&sealed); err != nil {
		return "", err
	}
	return token, c.unseal(sealed, &token)
}

// CheckJoin 报告接入口令还能不能用：环境删了、给口令的人停用了就不能。
func (c *Core) CheckJoin(token string) (env, user string, err error) {
	err = c.db.QueryRow("SELECT env, created_by FROM join_tokens JOIN users ON username = created_by WHERE token = ? AND NOT disabled AND role <> ?", hash(token), Viewer).Scan(&env, &user)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", Bad("这条接入命令不能用了，请在“主机资产”页面重新复制")
	}
	return env, user, err
}

// Join 登记一台机器。以前接过的沿用原来的记录，装在上面的东西还对得上；口令换新的，删过的恢复。
func (c *Core) Join(j proto.Join) (*proto.Joined, error) {
	env, user, err := c.CheckJoin(j.Token)
	if err != nil {
		return nil, err
	}
	h, err := c.owner(j.Before)
	if err != nil {
		return nil, err
	}
	// 只看身份不够：从接过的虚拟机克隆出来的机器，身份和原来那台一样，地址不一样。
	if h != nil && !slices.Contains(append(j.Facts.IPs, j.Address), h.IP) {
		h = nil
	}
	name, ip := cmp.Or(j.Name, j.Hostname), cmp.Or(j.IP, j.Address)
	if h != nil {
		name, ip = cmp.Or(j.Name, h.Name), cmp.Or(j.IP, h.IP)
	}
	if name, ip, err = hostNamed(name, ip); err != nil {
		return nil, err
	}
	// 同名同地址的就是原来那台，例如重装过系统，或者人用 --name、--ip 指定接回哪一条。
	same, err := list(c.db, scanHost, "SELECT "+hostColumns+" FROM hosts WHERE env = ? AND name = ? AND ip = ? ORDER BY deleted_at DESC NULLS FIRST LIMIT 1", env, name, ip)
	if err != nil {
		return nil, err
	}
	if len(same) > 0 && (h == nil || !same[0].Deleted) {
		h = &same[0]
	}
	if h == nil {
		h = &Host{ID: NewID(), Env: env}
	}
	e, err := c.move(h, env)
	if err != nil {
		return nil, err
	}
	out := &proto.Joined{ID: h.ID, Secret: NewSecret(), Env: e.Name, Name: name, IP: ip}
	if _, err := c.db.Exec("INSERT OR IGNORE INTO hosts(id, env, name, ip, secret, facts, last_seen, created_at) VALUES(?,?,?,?,'','{}',0,?)", h.ID, env, name, ip, now()); err != nil {
		return nil, err
	}
	if err := c.saveHost("env = ?, name = ?, ip = ?, secret = ?, facts = ?, deleted_at = NULL", env, name, ip, hash(out.Secret), toJSON(j.Facts), h.ID); err != nil {
		return nil, err
	}
	c.Record(user, "接入主机", name, ip)
	return out, nil
}

// move 核对一台机器能不能放到另一个环境：上面装着东西的不能，那些安装还在原来的环境里。
func (c *Core) move(h *Host, env string) (*Env, error) {
	to, err := c.env(env)
	if err != nil || h.Env == env || h.Deleted {
		return to, err
	}
	used, err := c.InstallsOn(h.ID)
	if err != nil {
		return nil, err
	}
	if len(used) > 0 {
		from, err := c.env(h.Env)
		if err != nil {
			return nil, err
		}
		return nil, BadField("env", "%s 在环境“%s”里装着 %s，先卸载才能换到别的环境", h.Name, from.Name, names(used))
	}
	return to, nil
}

// saveHost 改一台机器的记录，同一个环境里不能有两台同名同地址的。
func (c *Core) saveHost(set string, args ...any) error {
	res, err := c.db.Exec("UPDATE OR IGNORE hosts SET "+set+" WHERE id = ?", args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BadField("name", "已经有同名同地址的主机")
	}
	return nil
}

func hostNamed(name, ip string) (string, string, error) {
	name, ip = strings.TrimSpace(name), strings.TrimSpace(ip)
	if name == "" || len(name) > 100 || strings.ContainsFunc(name, unicode.IsSpace) { // 脚本里几个名字用空格隔开
		return "", "", BadField("name", "主机名 1 到 100 个字符，不能有空格")
	}
	if net.ParseIP(ip) == nil {
		return "", "", BadField("ip", "%q 不是正确的 IP 地址", ip)
	}
	return name, ip, nil
}

// owner 按身份找机器，删掉的也算，对不上返回 nil。
func (c *Core) owner(credential string) (*Host, error) {
	id, secret, _ := strings.Cut(credential, ".")
	var stored string
	err := c.db.QueryRow("SELECT secret FROM hosts WHERE id = ?", id).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || subtle.ConstantTimeCompare([]byte(stored), []byte(hash(secret))) != 1 {
		return nil, err
	}
	return getHost(c.db, id)
}

// HostBy 核对节点程序的身份。删掉的机器会得到 proto.Deleted，节点程序看到就卸掉自己；当时离线的，等连上来再卸。
func (c *Core) HostBy(credential string) (*Host, error) {
	h, err := c.owner(credential)
	switch {
	case err != nil:
		return nil, err
	case h == nil:
		return nil, &Error{Status: 401, Text: "平台不认识这台机器，请重新接入"}
	case h.Deleted:
		return nil, &Error{Status: 410, Text: "这台机器已经在平台上删掉", Code: proto.Deleted}
	}
	return h, nil
}

// Seen 记下机器还在线，和它的最新情况。
func (c *Core) Seen(h *Host, facts proto.Facts) error {
	if now()-h.LastSeen < seenPeriod.Milliseconds() && toJSON(facts) == toJSON(h.Facts) {
		return nil
	}
	_, err := c.db.Exec("UPDATE hosts SET last_seen = ?, facts = ? WHERE id = ?", now(), toJSON(facts), h.ID)
	return err
}

// UpdateHost 改名字、脚本里用的地址（多网卡的机器可能要换一个）和所在的环境。换了环境时返回新环境的名字。
func (c *Core) UpdateHost(id, env, name, ip string) (h *Host, moved string, err error) {
	if h, err = getHost(c.db, id); err != nil {
		return nil, "", err
	}
	if name, ip, err = hostNamed(name, ip); err != nil {
		return nil, "", err
	}
	to, err := c.move(h, env)
	if err != nil {
		return nil, "", err
	}
	if err := c.saveHost("env = ?, name = ?, ip = ?", env, name, ip, id); err != nil {
		return nil, "", err
	}
	if h.Env != env {
		moved = to.Name
	}
	h.Env, h.Name, h.IP = env, name, ip
	return h, moved, nil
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
		return nil, Bad("%s 上还装着 %s，先卸载再删", h.Name, names(used))
	}
	_, err = c.db.Exec("UPDATE hosts SET deleted_at = ? WHERE id = ?", now(), id)
	c.changed()
	return h, err
}

// OnHost 是装在一台机器上的一套东西。
type OnHost struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Package string `json:"package"`
}

func names(all []OnHost) string {
	var out []string
	for _, i := range all {
		out = append(out, i.Name)
	}
	return strings.Join(out, "、")
}

// InstallsOn 列出这台机器上装着的，和最近一次改动用到它的（装到一半也算）。
func (c *Core) InstallsOn(host string) ([]OnHost, error) {
	return list(c.db, func(scan func(...any) error, i *OnHost) error { return scan(&i.ID, &i.Name, &i.Package) }, `
		SELECT i.id, i.name, i.package FROM installs i JOIN runs r ON r.id = `+lastChange+`
		WHERE i.removed_at IS NULL AND (instr(i.hosts, '"' || ?1 || '"') OR instr(r.hosts, '"' || ?1 || '"')) ORDER BY i.name`, host)
}

// HostRun 是在一台机器上做过的一次执行。Status 只看这台机器自己做得怎么样。
type HostRun struct {
	ID         string `json:"id"`
	InstallID  string `json:"installId"`
	Name       string `json:"name"`
	Action     string `json:"action"`
	Version    string `json:"version"`
	OldVersion string `json:"oldVersion"`
	Status     string `json:"status"`
	CreatedBy  string `json:"createdBy"`
	CreatedAt  int64  `json:"createdAt"`
	FinishedAt *int64 `json:"finishedAt"`
}

// RunsOn 列出最近在一台机器上做过的，新的在前。平台自动做的检查太多，不列。
func (c *Core) RunsOn(host string, limit int) ([]HostRun, error) {
	return list(c.db, func(scan func(...any) error, r *HostRun) error {
		var states string
		err := scan(&r.ID, &r.InstallID, &r.Name, &r.Action, &r.Version, &r.OldVersion, &r.Status, &r.CreatedBy, &r.CreatedAt, &r.FinishedAt, &states)
		has := func(s string) bool { return strings.Contains(states, s) }
		switch {
		case has(TaskFailed):
			r.Status = RunFailed
		case r.FinishedAt == nil || has(TaskCanceled) || has(TaskWaiting): // 没做完的，和整次执行一样
		default:
			r.Status = RunSuccess
		}
		return err
	}, `SELECT r.id, r.install_id, i.name, r.action, r.version, r.old_version, r.status, r.created_by, r.created_at, r.finished_at, group_concat(t.status)
		FROM tasks t JOIN runs r ON r.id = t.run_id JOIN installs i ON i.id = r.install_id
		WHERE t.host_id = ? AND (r.action <> 'check' OR r.created_by <> '') GROUP BY r.id ORDER BY r.created_at DESC, r.rowid DESC LIMIT ?`, host, limit)
}
