package core

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"hiops/internal/proto"
)

func open(t *testing.T) *Core {
	t.Helper()
	c, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func (c *Core) firstEnv(t *testing.T) string {
	t.Helper()
	envs, err := c.Envs()
	if err != nil || len(envs) == 0 {
		t.Fatal(envs, err)
	}
	return envs[0].ID
}

// host 登记一台在线的机器。
func host(t *testing.T, c *Core, name, ip string) *Host {
	t.Helper()
	token, _, err := c.JoinToken(c.firstEnv(t), "admin")
	if err != nil {
		t.Fatal(err)
	}
	j, err := c.Join(proto.Join{Token: token, Name: name, IP: ip, Facts: proto.Facts{Arch: "amd64"}})
	if err != nil {
		t.Fatal(err)
	}
	return online(t, c, j.ID, true)
}

func online(t *testing.T, c *Core, id string, on bool) *Host {
	t.Helper()
	at := now()
	if !on {
		at = 0
	}
	if _, err := c.db.Exec("UPDATE hosts SET last_seen = ? WHERE id = ?", at, id); err != nil {
		t.Fatal(err)
	}
	h, err := getHost(c.db, id)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func addPackage(t *testing.T, c *Core, yaml string) *Package {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := c.AddPackage(dir, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// do 让一台机器领一件活并交结果，返回这件活。没有活返回 nil。
func do(t *testing.T, c *Core, h *Host, res proto.Result) *proto.Task {
	t.Helper()
	task, _, err := c.Claim(h, nil)
	if err != nil {
		t.Fatal(err)
	}
	if task != nil {
		if err := c.Finish(h, task.ID, res); err != nil {
			t.Fatal(err)
		}
	}
	return task
}

// finish 让几台机器把活都做完，返回做过的“步骤@机器”。
func finish(t *testing.T, c *Core, hosts ...*Host) []string {
	t.Helper()
	var done []string
	for again := true; again; {
		again = false
		for _, h := range hosts {
			if task := do(t, c, h, proto.Result{}); task != nil {
				done, again = append(done, strings.TrimSpace(task.Kind+" "+task.Script)+"@"+h.Name), true
			}
		}
	}
	return done
}

func status(t *testing.T, c *Core, id, want string) *Install {
	t.Helper()
	i, err := c.Install(id)
	if err != nil {
		t.Fatal(err)
	}
	if i.Status() != want {
		r, _ := c.Run(i.Last.ID)
		t.Fatalf("状态是 %s，应该是 %s：%+v", i.Status(), want, r.Tasks)
	}
	return i
}

func refused(t *testing.T, err error, text string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || !strings.Contains(e.Text, text) {
		t.Fatalf("应该拒绝并提到 %q，实际 %v", text, err)
	}
}

func TestLogin(t *testing.T) {
	c := open(t)
	data, err := os.ReadFile(c.InitialPasswordFile())
	if err != nil {
		t.Fatal(err)
	}
	initial := strings.TrimSpace(string(data))
	token, u, err := c.Login("Admin ", initial)
	if err != nil || !u.MustChange || u.Role != Admin {
		t.Fatal(u, err)
	}
	other, _, _ := c.Login("admin", initial)
	refused(t, c.ChangePassword(u, "wrong", "Better-pass-1", token), "原密码不对")
	refused(t, c.ChangePassword(u, initial, "short", token), "至少 10 位")
	if err := c.ChangePassword(u, initial, "Better-pass-1", token); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.InitialPasswordFile()); err == nil {
		t.Fatal("改过密码后初始密码文件应该删掉")
	}
	if u, _ := c.Session(token); u == nil || u.MustChange {
		t.Fatal("当前登录应该还在", u)
	}
	if u, _ := c.Session(other); u != nil {
		t.Fatal("别处的登录应该退出")
	}
	for range maxFailures {
		_, _, err := c.Login("admin", "nope")
		refused(t, err, "用户名或密码不对")
	}
	_, _, err = c.Login("admin", "Better-pass-1")
	refused(t, err, "锁定")
	// 平台开着的时候在命令行重设，锁定跟着解除。
	password, err := ResetOffline(c.Dir, "ADMIN")
	if err != nil {
		t.Fatal(err)
	}
	if _, u, err := c.Login("admin", password); err != nil || !u.MustChange {
		t.Fatal(u, err)
	}
	if u, _ := c.Session(token); u != nil {
		t.Fatal("重设密码后旧的登录应该退出")
	}
}

func TestUsers(t *testing.T) {
	c := open(t)
	password, err := c.AddUser("li.si", "李四", Operator)
	if err != nil {
		t.Fatal(err)
	}
	_, u, err := c.Login("li.si", password)
	if err != nil || !u.Can(Viewer) || !u.Can(Operator) || u.Can(Admin) {
		t.Fatal(u, err)
	}
	_, err = c.AddUser("LI.SI", "重复", Viewer)
	refused(t, err, "已经有")
	users, _ := c.Users()
	_, err = c.UpdateUser(users[0].ID, "管理员", Viewer, false)
	refused(t, err, "管理员")
	if _, err := c.UpdateUser(u.ID, "李四", Viewer, true); err != nil {
		t.Fatal(err)
	}
	_, _, err = c.Login("li.si", password)
	refused(t, err, "停用")
}

func TestOneProcessPerDirectory(t *testing.T) {
	c := open(t)
	if _, err := Open(c.Dir); err == nil || !strings.Contains(err.Error(), "正被另一个") {
		t.Fatal("同一个目录不能开两次", err)
	}
}

// 新版本改表之前要留一份旧库。
func TestBackupBeforeMigration(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	c.Record("admin", "做了点什么", "", "")
	c.Close()
	old := schema
	defer func() { schema = old }()
	schema = append(slices.Clone(old), "ALTER TABLE events ADD COLUMN extra TEXT")
	if c, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	c.Close()
	db, err := sql.Open("sqlite", filepath.Join(dir, fmt.Sprintf("hiops.db.before-%d", len(schema))))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, events int
	if err := db.QueryRow("SELECT (SELECT user_version FROM pragma_user_version), (SELECT count(*) FROM events)").Scan(&version, &events); err != nil {
		t.Fatal(err)
	}
	if version != len(old) || events != 1 {
		t.Fatal(version, events)
	}
	schema = old
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "更新版本") {
		t.Fatal("旧程序不能打开新库", err)
	}
}

func TestEvents(t *testing.T) {
	c := open(t)
	c.Record("admin", "安装", "ES 100%", "elasticsearch 8.15.0")
	c.Record("li.si", "登录", "10.0.0.1", "")
	all, err := c.Events("", 0, 1)
	if err != nil || len(all) != 1 || all[0].User != "li.si" {
		t.Fatal(all, err)
	}
	if next, _ := c.Events("", all[0].ID, 10); len(next) != 1 || next[0].Action != "安装" {
		t.Fatal(next)
	}
	if found, _ := c.Events("100%", 0, 10); len(found) != 1 {
		t.Fatal(found)
	}
	if found, _ := c.Events("0_0", 0, 10); len(found) != 0 {
		t.Fatal("下划线不是通配符", found)
	}
}
