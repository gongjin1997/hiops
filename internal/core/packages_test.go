package core

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/proto"
)

const simple = "name: es\nversion: %s\ninstall:\n  - name: 装\n    run: echo %s\n"

func TestPackages(t *testing.T) {
	c := open(t)
	yaml := func(version, body string) string {
		return strings.Replace(strings.Replace(simple, "%s", version, 1), "%s", body, 1)
	}
	first := addPackage(t, c, yaml("1.9.0", "a"))
	if again := addPackage(t, c, yaml("1.9.0", "a")); again.CreatedAt != first.CreatedAt {
		t.Fatal("一样的包再加一次不该变")
	}
	addPackage(t, c, yaml("1.10.0", "b"))
	all, err := c.Packages()
	if err != nil || len(all) != 2 || all[0].Version != "1.10.0" {
		t.Fatal("新版本应该在前", all, err)
	}

	dir := filepath.Join(c.ImportDir(), "es")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "package.yaml"), []byte(yaml("1.9.0", "changed")), 0o600)
	os.WriteFile(filepath.Join(c.ImportDir(), "坏的.tar.gz"), []byte("不是压缩包"), 0o600)
	if in, err := c.Incomings(); err != nil || len(in) != 2 {
		t.Fatal(in, err)
	}
	var exists *ErrExists
	if _, err := c.Import("es", "admin", false); !errors.As(err, &exists) {
		t.Fatal("同版本不同内容要先问", err)
	}
	if p, err := c.Import("es", "admin", true); err != nil || p.Digest == first.Digest {
		t.Fatal(p, err)
	}
	_, err = c.Import("坏的.tar.gz", "admin", false)
	refused(t, err, "")
	_, err = c.Import("../hiops.db", "admin", false)
	refused(t, err, "文件名不对")
	_, err = c.Upload(bytes.NewReader([]byte("x")), "admin", false)
	refused(t, err, "")
}

func TestDeletePackage(t *testing.T) {
	c := open(t)
	h := host(t, c, "node-1", "10.0.0.1")
	p := addPackage(t, c, "name: es\nversion: 1\ninstall:\n  - {name: 装, run: echo}\n")
	i, err := c.Create(Request{Env: h.Env, Name: "ES", Package: "es", Version: "1", Hosts: map[string][]string{"node": {h.ID}}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	finish(t, c, h)
	_, err = c.DeletePackage("es", "1")
	refused(t, err, "ES 正在用")
	if _, err := c.Uninstall(i.ID, false, "admin"); err != nil {
		t.Fatal(err)
	}
	finish(t, c, h)
	status(t, c, i.ID, StatusRemoved)
	blob, _ := c.Blob(p.Files[0].Sum)
	long := time.Now().Add(-2 * time.Hour)
	os.Chtimes(blob, long, long)
	if _, err := c.DeletePackage("es", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(blob); err == nil {
		t.Fatal("没人用的文件应该清掉")
	}
	if out, err := c.Outputs(i); err != nil || len(out) != 0 {
		t.Fatal("包没了也要能看以前的安装", out, err)
	}
}

func TestCompareVersions(t *testing.T) {
	order := []string{"0.9", "1.0-rc1", "1.0-rc2", "1.0", "1.0.1", "1.9", "1.10", "2.0.0", "10"}
	for i := range order {
		for j := range order {
			got := CompareVersions(order[i], order[j])
			if (got < 0) != (i < j) || (got == 0) != (i == j) {
				t.Errorf("%s 和 %s 比出来 %d", order[i], order[j], got)
			}
		}
	}
	if CompareVersions("v1.0", "1.0.0") != 0 {
		t.Error("v1.0 和 1.0.0 一样")
	}
}

func TestHosts(t *testing.T) {
	c := open(t)
	h := host(t, c, "node-1", "10.0.0.1")
	if again := host(t, c, "node-1", "10.0.0.1"); again.ID != h.ID {
		t.Fatal("同一台机器重新接入，编号不该变")
	}
	if _, err := c.DeleteHost(h.ID); err != nil {
		t.Fatal(err)
	}
	if all, _ := c.Hosts(h.Env); len(all) != 0 {
		t.Fatal(all)
	}
	if back := host(t, c, "node-1", "10.0.0.1"); back.ID != h.ID || back.Deleted {
		t.Fatal("删过的机器接回来应该恢复", back)
	}
	token, _ := c.JoinToken(h.Env, "admin")
	j, err := c.Join(proto.Join{Token: token, Name: "node-2", IP: "10.0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.HostBy(j.ID + "." + j.Secret); err != nil || got.Name != "node-2" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"", j.ID, j.ID + ".x", "x." + j.Secret} {
		if _, err := c.HostBy(bad); err == nil {
			t.Fatalf("%q 不该通过", bad)
		}
	}
	_, _, err = c.UpdateHost(j.ID, h.Env, "node-1", "10.0.0.1")
	refused(t, err, "同名同地址")
	if h, moved, err := c.UpdateHost(j.ID, h.Env, "node-3", "10.0.0.3"); err != nil || h.IP != "10.0.0.3" || moved != "" {
		t.Fatal(h, moved, err)
	}
	if _, err := c.DeleteHost(h.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.UpdateHost(j.ID, h.Env, "node-1", "10.0.0.1"); err != nil {
		t.Fatal("名字和地址只和还在的比，删掉的不占着", err)
	}
	_, _, err = c.UpdateHost(j.ID, h.Env, "node 1", "10.0.0.1")
	refused(t, err, "不能有空格")
	_, err = c.Join(proto.Join{Token: "过期的", Name: "x", IP: "10.0.0.9"})
	refused(t, err, "不能用了")
	_, err = c.DeleteEnv(h.Env)
	refused(t, err, "0 套软件、1 台机器")
}

// 平台换了地址要重新接入：页面上改过名字的机器还是原来那台，装在上面的东西才对得上。
func TestJoinAgain(t *testing.T) {
	c := open(t)
	env := c.firstEnv(t)
	token, _ := c.JoinToken(env, "admin")
	join := func(j proto.Join) *proto.Joined {
		t.Helper()
		j.Token = token
		out, err := c.Join(j)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	machine := proto.Join{Hostname: "localhost", Address: "10.0.0.1", Facts: proto.Facts{IPs: []string{"10.0.0.1", "192.168.0.1"}}}
	first := join(machine)
	if first.Name != "localhost" || first.IP != "10.0.0.1" {
		t.Fatal(first)
	}
	if _, _, err := c.UpdateHost(first.ID, env, "db1", "192.168.0.1"); err != nil {
		t.Fatal(err)
	}
	machine.Before = first.ID + "." + first.Secret
	again := join(machine)
	if again.ID != first.ID || again.Name != "db1" || again.IP != "192.168.0.1" || again.Secret == first.Secret {
		t.Fatal("改过名字的机器应该还是原来那台", again)
	}
	if _, err := c.HostBy(first.ID + "." + first.Secret); err == nil {
		t.Fatal("旧口令应该作废")
	}

	machine.Before, machine.Name = again.ID+"."+again.Secret, "db2"
	if named := join(machine); named.ID != first.ID || named.Name != "db2" {
		t.Fatal("指定了名字就改名，不是新机器", named)
	} else {
		machine.Before, machine.Name = named.ID+"."+named.Secret, ""
	}
	if _, err := c.DeleteHost(first.ID); err != nil {
		t.Fatal(err)
	}
	back := join(machine)
	if h, err := c.HostBy(back.ID + "." + back.Secret); err != nil || h.ID != first.ID || h.Name != "db2" {
		t.Fatal("删过的机器接回来应该恢复", h, err)
	}

	clone := proto.Join{Before: back.ID + "." + back.Secret, Hostname: "clone", Address: "10.0.0.2", Facts: proto.Facts{IPs: []string{"10.0.0.2"}}}
	if out := join(clone); out.ID == first.ID || out.Name != "clone" {
		t.Fatal("克隆出来的是另一台", out)
	}
	if _, err := c.HostBy(back.ID + "." + back.Secret); err != nil {
		t.Fatal("原来那台不该受影响", err)
	}
	// 已经多出一台的，指定成原来的名字和地址就接回去。
	lost := proto.Join{Name: "db2", IP: "192.168.0.1", Hostname: "localhost", Address: "10.0.0.1"}
	if out := join(lost); out.ID != first.ID {
		t.Fatal(out)
	}
}

// 接错了环境能换过去；上面装着东西的不能换，那些安装还在原来的环境里。
func TestMoveHost(t *testing.T) {
	c := open(t)
	h := host(t, c, "node-1", "10.0.0.1")
	other, err := c.SaveEnv("", "生产")
	if err != nil {
		t.Fatal(err)
	}
	if got, moved, err := c.UpdateHost(h.ID, other.ID, "node-1", "10.0.0.1"); err != nil || got.Env != other.ID || moved != "生产" {
		t.Fatal(got, moved, err)
	}
	if all, _ := c.Hosts(h.Env); len(all) != 0 {
		t.Fatal(all)
	}
	// 在机器上用另一个环境的接入命令再接一次，也是换过去，不会两边各有一条
	token, _ := c.JoinToken(h.Env, "admin")
	secret := func() string {
		s := NewSecret()
		c.db.Exec("UPDATE hosts SET secret = ? WHERE id = ?", hash(s), h.ID)
		return h.ID + "." + s
	}
	again := proto.Join{Token: token, Before: secret(), Hostname: "node-1", Address: "10.0.0.1"}
	if j, err := c.Join(again); err != nil || j.ID != h.ID {
		t.Fatal(j, err)
	}
	if all, _ := c.Hosts(other.ID); len(all) != 0 {
		t.Fatal(all)
	}

	addPackage(t, c, "name: es\nversion: 1.0\ninstall:\n  - {name: 装, run: x}\n")
	i := install(t, c, Request{Env: h.Env, Name: "搜索", Package: "es", Version: "1.0", Hosts: map[string][]string{"node": {h.ID}}})
	_, _, err = c.UpdateHost(h.ID, other.ID, "node-1", "10.0.0.1")
	refused(t, err, "装着 搜索，先卸载才能换")
	again.Before = secret()
	again.Token, _ = c.JoinToken(other.ID, "admin")
	_, err = c.Join(again)
	refused(t, err, "装着 搜索")
	if on, err := c.InstallsOn(h.ID); err != nil || len(on) != 1 || on[0] != (OnHost{i.ID, "搜索", "es"}) {
		t.Fatal(on, err)
	}
}

// 接入命令一直是同一条；人停用了、环境删了就不能再用。
func TestJoinToken(t *testing.T) {
	c := open(t)
	env, _ := c.SaveEnv("", "生产")
	if _, err := c.AddUser("li.si", "", Operator); err != nil {
		t.Fatal(err)
	}
	mine, err := c.JoinToken(env.ID, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := c.JoinToken(env.ID, "admin"); again != mine {
		t.Fatal("应该还是那一条")
	}
	other, _ := c.JoinToken(env.ID, "li.si")
	if id, user, err := c.CheckJoin(other); err != nil || id != env.ID || user != "li.si" || other == mine {
		t.Fatal(id, user, err)
	}
	users, _ := c.Users()
	if _, err := c.UpdateUser(users[1].ID, "", Operator, true); err != nil {
		t.Fatal(err)
	}
	_, _, err = c.CheckJoin(other)
	refused(t, err, "不能用了")
	if _, err := c.DeleteEnv(env.ID); err != nil {
		t.Fatal(err)
	}
	_, _, err = c.CheckJoin(mine)
	refused(t, err, "不能用了")
	_, err = c.JoinToken(env.ID, "admin")
	refused(t, err, "没有这个环境")
	if again, err := c.SaveEnv("", "生产"); err != nil || again.ID == env.ID {
		t.Fatal("名字应该让出来了", err)
	}
	if all, _ := c.Envs(); len(all) != 2 {
		t.Fatal(all)
	}
}

// 一台机器上做过的：只看它自己做得怎么样，平台自动做的检查不列。
func TestRunsOn(t *testing.T) {
	c := open(t)
	a, b, w := host(t, c, "a", "10.0.0.1"), host(t, c, "b", "10.0.0.2"), host(t, c, "w", "10.0.0.3")
	addPackage(t, c, "name: p\nversion: 1\nhosts: [{role: node, max: 0}]\ninstall:\n  - {name: 装, run: go}\n  - {name: 逐台, serial: true, run: go}\ncheck: [{name: 好, run: ok}]\n")
	i := install(t, c, Request{Env: a.Env, Name: "一套", Package: "p", Version: "1", Hosts: map[string][]string{"node": {a.ID, b.ID, w.ID}}})
	on := func(h *Host, want ...string) {
		t.Helper()
		all, err := c.RunsOn(h.ID, 10)
		var got []string
		for _, r := range all {
			got = append(got, r.Action+" "+r.Status)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatal(h.Name, got, err)
		}
	}
	for range 2 {
		for _, h := range []*Host{a, b, w} {
			do(t, c, h, proto.Result{})
		}
	}
	on(a, "install running")
	do(t, c, a, proto.Result{})
	do(t, c, b, proto.Result{Error: "坏了"})
	on(b, "install failed")
	on(w, "install failed") // 还没轮到它就停了
	if _, _, err := c.Retry(i.Last.ID); err != nil {
		t.Fatal(err)
	}
	for _, h := range []*Host{b, w} {
		do(t, c, h, proto.Result{})
	}
	for _, h := range []*Host{a, b, w} {
		res := proto.Result{}
		if h == b {
			res.Error = "没起来"
		}
		do(t, c, h, res)
	}
	on(a, "install success") // 它自己的都做好了
	on(b, "install failed")
	if _, _, err := c.Skip(i.Last.ID); err != nil {
		t.Fatal(err)
	}
	status(t, c, i.ID, StatusOK)
	if err := c.Patrol(0); err != nil {
		t.Fatal(err)
	}
	finish(t, c, a, b, w)
	on(w, "install success")
	if _, err := c.Host("没有"); err == nil {
		t.Fatal("没有的主机要报错")
	}
}
