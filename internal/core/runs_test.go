package core

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/proto"
)

const cluster = `
name: k8s
title: K8s
version: %s
kind: base
hosts:
  - {role: master, title: 控制节点, max: 3}
  - {role: worker, title: 工作节点, min: 0}
params:
  - {name: PORT, title: 端口, type: port, default: 6443, on: master}
  - {name: ADMIN_PASSWORD, title: 管理员密码, type: password, generate: true}
install:
  - {name: 初始化, on: master, first: true, run: init}
  - {name: 加入, run: join}
  - {name: 逐台重启, serial: true, on: [worker, master], run: restart}
upgrade:
  - {name: 升级, run: upgrade}
uninstall:
  - {name: 重置, run: reset}
check:
  - {name: 接口通, on: master, first: true, http: "https://${HIOPS_FIRST_MASTER}:${PORT}/healthz", expect: "${JOIN}"}
outputs:
  - {name: API, title: 接口地址, value: "https://${HIOPS_FIRST}:${PORT}"}
  - {name: JOIN, title: 加入口令, value: "${JOIN}", secret: true}
`

const app = `
name: app
version: %s
params:
  - {name: API, title: 接口, from: k8s.API}
  - {name: TOKEN, title: 口令, type: password, from: k8s.JOIN}
  - {name: NAME, title: 名字}
  - {name: DEBUG, title: 调试, type: bool}
  - {name: NOTE, title: 备注, optional: true, default: 默认备注}
install:
  - {name: 装, run: deploy}
`

func install(t *testing.T, c *Core, r Request) *Install {
	t.Helper()
	i, err := c.Create(r, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return i
}

// 步骤的先后、只在第一台做、逐台做、一台机器两个角色只做一次、前一步写出的值后一步能用。
func TestOrder(t *testing.T) {
	c := open(t)
	a, b, w := host(t, c, "a", "10.0.0.1"), host(t, c, "b", "10.0.0.2"), host(t, c, "w", "10.0.0.3")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	i := install(t, c, Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0",
		Hosts: map[string][]string{"master": {a.ID, b.ID, a.ID}, "worker": {w.ID, a.ID}}})

	for _, h := range []*Host{b, w, a} { // 第一步每台都做
		task := do(t, c, h, proto.Result{})
		if task.Kind != proto.Prepare || len(task.Files) != 1 {
			t.Fatalf("%+v", task)
		}
		if wants := h != w; wants != (len(task.Ports) == 1) {
			t.Fatal("端口只查用到它的角色", h.Name, task.Ports)
		}
	}
	if task := do(t, c, b, proto.Result{}); task != nil {
		t.Fatal("初始化只在第一台做", task.Script)
	}
	task := do(t, c, a, proto.Result{Outputs: map[string]string{"JOIN": "abc123", "HIOPS_IP": "伪造", "bad": "x"}})
	want := map[string]string{"HIOPS_ACTION": "install", "HIOPS_ROLE": "master", "HIOPS_INDEX": "0", "HIOPS_IP": "10.0.0.1", "HIOPS_HOSTS": "10.0.0.1 10.0.0.2 10.0.0.3",
		"HIOPS_HOSTS_MASTER": "10.0.0.1 10.0.0.2", "HIOPS_HOSTS_WORKER": "10.0.0.3 10.0.0.1", "HIOPS_FIRST_WORKER": "10.0.0.3",
		"HIOPS_NAMES": "a b w", "HIOPS_NAMES_WORKER": "w a", "PORT": "6443", "HIOPS_VERSION": "1.0", "HIOPS_ARCH": "amd64"}
	for k, v := range want {
		if task.Env[k] != v {
			t.Errorf("%s 是 %q，应该是 %q", k, task.Env[k], v)
		}
	}
	if len(task.Env["ADMIN_PASSWORD"]) != 16 || !slices.Contains(task.Secrets, task.Env["ADMIN_PASSWORD"]) {
		t.Error("密码没生成，或者没说要遮住")
	}
	for _, h := range []*Host{a, b, w} {
		task := do(t, c, h, proto.Result{})
		if task.Script != "join" || task.Env["JOIN"] != "abc123" || task.Env["HIOPS_IP"] != h.IP || !slices.Contains(task.Secrets, "abc123") {
			t.Fatalf("%s %+v", h.Name, task)
		}
	}
	// 逐台：按写的角色顺序 worker 先，w 在做时别人领不到。
	busy, _, _ := c.Claim(w, nil)
	if busy == nil || do(t, c, a, proto.Result{}) != nil || do(t, c, b, proto.Result{}) != nil {
		t.Fatal("逐台做时应该只有一台有活")
	}
	c.Finish(w, busy.ID, proto.Result{})
	if got := finish(t, c, b, a, w); !slices.Equal(got, []string{"run restart@a", "run restart@b", "http@a"}) {
		t.Fatal(got)
	}
	i = status(t, c, i.ID, StatusOK)
	out, err := c.Outputs(i)
	if err != nil || i.Version != "1.0" || len(out) != 2 || out[0].Value != "https://10.0.0.1:6443" || out[1].Value != "" {
		t.Fatal(i.Version, out, err)
	}
	if _, v, err := c.Secret(i.ID, "JOIN"); err != nil || v != "abc123" {
		t.Fatal(v, err)
	}
}

func TestRetrySkipStop(t *testing.T) {
	c := open(t)
	a, b := host(t, c, "a", "10.0.0.1"), host(t, c, "b", "10.0.0.2")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	i := install(t, c, Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID, b.ID}}})
	do(t, c, a, proto.Result{})
	do(t, c, b, proto.Result{})
	do(t, c, a, proto.Result{})
	do(t, c, a, proto.Result{Error: "磁盘坏了"})
	status(t, c, i.ID, StatusRunning) // b 还在做，等它做完再一起报
	do(t, c, b, proto.Result{})
	i = status(t, c, i.ID, StatusFailed)
	if i.Version != "" || i.Last.Status != RunFailed {
		t.Fatal(i.Version, i.Last.Status)
	}
	_, err := c.Check(i.ID, "admin")
	refused(t, err, "没做完")

	run := i.Last.ID
	if _, _, err := c.Retry(run); err != nil {
		t.Fatal(err)
	}
	if task := do(t, c, b, proto.Result{}); task != nil {
		t.Fatal("成功过的不用再做", task)
	}
	if task := do(t, c, a, proto.Result{Error: "还是坏的"}); task.Attempt != 2 || task.Script != "join" {
		t.Fatalf("%+v", task)
	}
	if _, _, err := c.Skip(run); err != nil {
		t.Fatal(err)
	}
	task, _, _ := c.Claim(a, nil)
	if task == nil || task.Script != "restart" {
		t.Fatalf("跳过以后接着做下一步：%+v", task)
	}
	_, _, err = c.Retry(run)
	refused(t, err, "只有失败或停止")

	if _, _, err := c.Stop(run); err != nil {
		t.Fatal(err)
	}
	if again, cancel, _ := c.Claim(a, []int64{task.ID}); again != nil || !slices.Equal(cancel, []int64{task.ID}) {
		t.Fatal("要通知机器停下", cancel)
	}
	status(t, c, i.ID, StatusRunning)
	c.Finish(a, task.ID, proto.Result{Error: "已停止"})
	if i = status(t, c, i.ID, StatusFailed); i.Last.Status != RunStopped {
		t.Fatal(i.Last.Status)
	}
	if _, _, err := c.Retry(run); err != nil {
		t.Fatal(err)
	}
	if got := finish(t, c, a, b); !slices.Equal(got, []string{"run restart@a", "run restart@b", "http@a"}) {
		t.Log(got)
	}
	// 初始化没写出 JOIN，检查要用它，要说清楚缺什么。
	i = status(t, c, i.ID, StatusFailed)
	r, _ := c.Run(run)
	if last := r.Tasks[len(r.Tasks)-1]; !strings.Contains(last.Error, "JOIN 没有值") {
		t.Fatal(last.Error)
	}
	if _, _, err := c.Skip(run); err != nil {
		t.Fatal(err)
	}
	status(t, c, i.ID, StatusOK)
	_, _, err = c.Stop(run)
	refused(t, err, "已经结束")
}

// 机器断线后点两次停止，不再等它。
func TestStopTwice(t *testing.T) {
	c := open(t)
	a := host(t, c, "a", "10.0.0.1")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	i := install(t, c, Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}}})
	task, _, _ := c.Claim(a, nil)
	// 没收到回话（比如网断了）再来问，补发同一件。
	if again, _, _ := c.Claim(a, nil); again == nil || again.ID != task.ID {
		t.Fatal(again)
	}
	c.Stop(i.Last.ID)
	status(t, c, i.ID, StatusRunning)
	c.Stop(i.Last.ID)
	status(t, c, i.ID, StatusFailed)
	if err := c.Finish(a, task.ID, proto.Result{}); err != nil {
		t.Fatal(err)
	}
	status(t, c, i.ID, StatusFailed) // 迟到的结果不算数
}

func TestParams(t *testing.T) {
	c := open(t)
	a := host(t, c, "a", "10.0.0.1")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	addPackage(t, c, fmt.Sprintf(app, "1.0"))
	base := install(t, c, Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}}})
	on := map[string][]string{"node": {a.ID}}
	r := Request{Env: a.Env, Name: "应用", Package: "app", Version: "1.0", Hosts: on, Sources: map[string]string{"k8s": base.ID}}
	_, err := c.Create(r, "admin")
	refused(t, err, "还没装好")
	for do(t, c, a, proto.Result{Outputs: map[string]string{"JOIN": "abc123"}}) != nil {
	}
	status(t, c, base.ID, StatusOK)
	_, err = c.Create(r, "admin")
	refused(t, err, "“名字”没填")
	r.Params = map[string]string{"NAME": "x", "NOTE": ""}
	i := install(t, c, r)
	if p := i.Last.Params; p["API"] != "https://10.0.0.1:6443" || p["TOKEN"] != "abc123" || p["DEBUG"] != "false" || p["NOTE"] != "" {
		t.Fatal(p)
	}
	finish(t, c, a)
	if used, _ := c.UsedBy(base); len(used) != 1 || used[0].Name != "应用" {
		t.Fatal(used)
	}
	stale := func() []string {
		t.Helper()
		i, _ := c.Install(i.ID)
		changed, err := c.Changed(i)
		if err != nil {
			t.Fatal(err)
		}
		return changed["k8s"]
	}
	if got := stale(); got != nil {
		t.Fatal(got)
	}

	// 被依赖的改了端口，重新执行应用就跟着变；自己填过的留着。
	if _, err := c.Change(base.ID, Request{Params: map[string]string{"PORT": "7443"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	finish(t, c, a)
	base = status(t, c, base.ID, StatusOK)
	if base.Last.Action != ActionUpdate || base.Last.Params["ADMIN_PASSWORD"] != base.Params["ADMIN_PASSWORD"] {
		t.Fatal("没改的密码不能变")
	}
	if got := stale(); !slices.Equal(got, []string{"接口"}) {
		t.Fatal("要说出哪一项还是旧的", got)
	}
	if i, err = c.Change(i.ID, Request{}, "admin"); err != nil {
		t.Fatal(err)
	}
	if p := i.Last.Params; p["API"] != "https://10.0.0.1:7443" || p["NAME"] != "x" || p["NOTE"] != "" {
		t.Fatal(p)
	}
	finish(t, c, a)
	if got := stale(); got != nil {
		t.Fatal(got)
	}

	// 不再取自那个安装，改成自己填。
	if i, err = c.Change(i.ID, Request{Params: map[string]string{"API": "http://other"}, Sources: map[string]string{"k8s": ""}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if p := i.Last.Params; p["API"] != "http://other" || p["TOKEN"] != "abc123" || len(i.Last.Sources) != 0 {
		t.Fatal(p, i.Last.Sources)
	}

	for _, bad := range []struct {
		change func(*Request)
		text   string
	}{
		{func(r *Request) { r.Name = "应用" }, "已经有叫"},
		{func(r *Request) { r.Name = " " }, "1 到 50 个字"},
		{func(r *Request) { r.Version = "9" }, "没有 k8s 9"},
		{func(r *Request) { r.Env = "x" }, "没有这个环境"},
		{func(r *Request) { r.Hosts = nil }, "至少选 1 台"},
		{func(r *Request) { r.Hosts = map[string][]string{"master": {"1", "2", "3", "4"}} }, "最多选 3 台"},
		{func(r *Request) { r.Hosts = map[string][]string{"master": {"x"}} }, "没有这个主机"},
		{func(r *Request) { r.Params = map[string]string{"PORT": "99999"} }, "1 到 65535"},
	} {
		r := Request{Env: a.Env, Name: "新的", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}}}
		bad.change(&r)
		_, err := c.Create(r, "admin")
		refused(t, err, bad.text)
	}
	online(t, c, a.ID, false)
	_, err = c.Create(Request{Env: a.Env, Name: "新的", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}}}, "admin")
	refused(t, err, "a（10.0.0.1） 离线")
}

func TestUpgradeAndRollback(t *testing.T) {
	c := open(t)
	a := host(t, c, "a", "10.0.0.1")
	for _, v := range []string{"1.0", "1.1", "1.2"} {
		addPackage(t, c, fmt.Sprintf(cluster, v))
	}
	on := map[string][]string{"master": {a.ID}}
	i := install(t, c, Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: on})
	join := proto.Result{Outputs: map[string]string{"JOIN": "abc123"}}
	for do(t, c, a, join) != nil {
	}
	change := func(version string, want string) {
		t.Helper()
		var err error
		if i, err = c.Change(i.ID, Request{Version: version}, "admin"); err != nil {
			t.Fatal(err)
		}
		if i.Last.Action != want {
			t.Fatalf("到 %s 是 %s，应该是 %s", version, i.Last.Action, want)
		}
	}
	change("1.1", ActionUpgrade)
	_, err := c.Change(i.ID, Request{Version: "1.2"}, "admin")
	refused(t, err, "正在升级")
	if got := finish(t, c, a); !slices.Equal(got, []string{"prepare@a", "run upgrade@a", "http@a"}) {
		t.Fatal(got)
	}
	if i = status(t, c, i.ID, StatusOK); i.Version != "1.1" {
		t.Fatal(i.Version)
	}

	// 升级到一半失败：版本还是原来的；可以回到原来的版本，也可以接着升。
	change("1.2", ActionUpgrade)
	do(t, c, a, proto.Result{})
	if task := do(t, c, a, proto.Result{Error: "坏了"}); task.Env["HIOPS_OLD_VERSION"] != "1.1" || task.Env["HIOPS_VERSION"] != "1.2" {
		t.Fatal(task.Env)
	}
	if i = status(t, c, i.ID, StatusFailed); i.Version != "1.1" || i.Current().Version != "1.2" {
		t.Fatal(i.Version)
	}
	change("1.2", ActionUpgrade) // 从头再做还是升级，从原来那个版本来
	if i.Last.OldVersion != "1.1" {
		t.Fatal(i.Last.OldVersion)
	}
	do(t, c, a, proto.Result{Error: "又坏了"})
	change("1.1", ActionRollback)
	if i.Last.OldVersion != "1.2" { // 机器上可能已经升了一半，回退的脚本要知道是从哪个版本退
		t.Fatal(i.Last.OldVersion)
	}
	do(t, c, a, proto.Result{Error: "回退也坏了"})
	change("1.1", ActionRollback)
	if i.Last.OldVersion != "1.2" {
		t.Fatal(i.Last.OldVersion)
	}
	finish(t, c, a)
	if i = status(t, c, i.ID, StatusOK); i.Version != "1.1" {
		t.Fatal(i.Version)
	}
	change("1.0", ActionRollback)
	finish(t, c, a)
	change("1.2", ActionUpgrade)
	finish(t, c, a)

	// 检查没过只是状态不正常，不影响别的。
	if _, err := c.Check(i.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	do(t, c, a, proto.Result{Error: "连不上"})
	i = status(t, c, i.ID, StatusUnhealthy)
	if runs, _ := c.Runs(i.ID); len(runs) != 9 || runs[0].Action != ActionCheck {
		t.Fatal(len(runs))
	}
	change("1.2", ActionUpdate)
	finish(t, c, a)
	status(t, c, i.ID, StatusOK)
}

const service = `
name: svc
version: 1
install:
  - {name: 装, run: install}
check:
  - {name: 进程在, run: alive, timeout: 1h}
  - {name: 接口通, http: "http://${HIOPS_IP}/", timeout: 20s}
`

// 检查每一步都做，一次看全哪些不好；服务坏了、好了各记一笔。
func TestCheck(t *testing.T) {
	c := open(t)
	a := host(t, c, "a", "10.0.0.1")
	addPackage(t, c, service)
	i := install(t, c, Request{Env: a.Env, Name: "服务", Package: "svc", Version: "1", Hosts: map[string][]string{"node": {a.ID}}})
	do(t, c, a, proto.Result{})
	do(t, c, a, proto.Result{})
	if task := do(t, c, a, proto.Result{}); task.Wait != 3600 || task.Timeout != 3600 {
		t.Fatal("装的时候等到超时为止", task.Wait, task.Timeout)
	}
	do(t, c, a, proto.Result{})
	status(t, c, i.ID, StatusOK)

	check := func(results ...string) *Install {
		t.Helper()
		if _, err := c.Check(i.ID, "admin"); err != nil {
			t.Fatal(err)
		}
		if i = status(t, c, i.ID, StatusRunning); i.Shown().Action != ActionCheck {
			t.Fatal(i.Shown().Action)
		}
		for _, text := range results {
			if task := do(t, c, a, proto.Result{Error: text}); task == nil || task.Wait != checkWait || task.Timeout > checkTimeout {
				t.Fatalf("%+v", task)
			}
		}
		i, _ = c.Install(i.ID)
		return i
	}
	i = check("进程不在", "连不上")
	r, _ := c.Run(i.Shown().ID)
	if i.Status() != StatusUnhealthy || r.Tasks[0].Error != "进程不在" || r.Tasks[1].Error != "连不上" {
		t.Fatalf("%s %+v", i.Status(), r.Tasks)
	}
	check("进程不在", "")
	if i = check("", ""); i.Status() != StatusOK {
		t.Fatal(i.Status())
	}
	events, _ := c.Events("检查", 0, 10)
	if len(events) != 2 || events[1].Action != "检查没过" || events[1].Detail != "进程不在" || events[0].Action != "检查恢复正常" || events[0].User != Platform {
		t.Fatalf("%+v", events)
	}

	// 停掉检查，状态回到检查以前。
	c.Check(i.ID, "admin")
	i, _ = c.Install(i.ID)
	if _, _, err := c.Stop(i.Doing.ID); err != nil {
		t.Fatal(err)
	}
	status(t, c, i.ID, StatusOK)
}

// 平台自己隔一会儿检查一遍，不打扰人，给人点的让路。
func TestPatrol(t *testing.T) {
	c := open(t)
	a := host(t, c, "a", "10.0.0.1")
	addPackage(t, c, service)
	on := map[string][]string{"node": {a.ID}}
	i := install(t, c, Request{Env: a.Env, Name: "服务", Package: "svc", Version: "1", Hosts: on})
	finish(t, c, a)
	patrol := func(every time.Duration, results ...string) {
		t.Helper()
		if err := c.Patrol(every); err != nil {
			t.Fatal(err)
		}
		for _, text := range results {
			if task := do(t, c, a, proto.Result{Error: text}); task == nil {
				t.Fatal("应该在检查")
			}
		}
		if task := do(t, c, a, proto.Result{}); task != nil {
			t.Fatal("不该再有活", task)
		}
	}
	patrol(time.Hour) // 刚装好，还不用查
	patrol(0, "", "")
	patrol(0, "进程不在", "连不上")
	i = status(t, c, i.ID, StatusUnhealthy)
	if runs, _ := c.Runs(i.ID); len(runs) != 2 || runs[0].CreatedBy != "" || i.Shown().ID != runs[0].ID {
		t.Fatalf("自动检查只留最近一次：%+v", runs)
	}

	// 正在查的时候：状态不变，机器重启了就再查一次，不算服务坏了。
	patrol(0, "", "")
	c.Patrol(0)
	i = status(t, c, i.ID, StatusOK)
	if runs, _ := c.Runs(i.ID); i.Doing == nil || i.Shown().Action != ActionInstall || len(runs) != 2 {
		t.Fatal("正在做的自动检查不给人看", i.Doing, len(runs))
	}
	do(t, c, a, proto.Result{Lost: true, Error: "重启了"})
	finish(t, c, a)
	status(t, c, i.ID, StatusOK)

	// 别的安装先做；等的时候说得出机器在忙谁的事。
	c.Patrol(0)
	other := install(t, c, Request{Env: a.Env, Name: "另一套", Package: "svc", Version: "1", Hosts: on})
	task, _, _ := c.Claim(a, nil)
	if task == nil || task.Install != other.ID {
		t.Fatalf("人点的先做：%+v", task)
	}
	i, _ = c.Install(i.ID)
	if r, _ := c.Run(i.Doing.ID); r.Tasks[0].Busy != "另一套" {
		t.Fatalf("%+v", r.Tasks)
	}
	c.Finish(a, task.ID, proto.Result{})
	c.Stop(other.Last.ID)

	// 改设置时检查让路。
	if _, err := c.Change(i.ID, Request{}, "admin"); err != nil {
		t.Fatal(err)
	}
	i = status(t, c, i.ID, StatusRunning)
	if got := finish(t, c, a); i.Doing != nil || !slices.Equal(got, []string{"prepare@a", "run install@a", "run alive@a", "http@a"}) {
		t.Fatal(got)
	}
	online(t, c, a.ID, false)
	patrol(0) // 离线的查不了，不算错
	status(t, c, i.ID, StatusOK)
}

// 从集群里去掉一台：其他机器先改好，再按卸载步骤清理它；它离线就不管，但脚本知道去掉了谁。
func TestRemoveHost(t *testing.T) {
	c := open(t)
	a, b, w := host(t, c, "a", "10.0.0.1"), host(t, c, "b", "10.0.0.2"), host(t, c, "w", "10.0.0.3")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	i := install(t, c, Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}, "worker": {b.ID, w.ID}}})
	all := func() {
		t.Helper()
		for again := true; again; {
			again = false
			for _, h := range []*Host{a, b, w} {
				again = do(t, c, h, proto.Result{Outputs: map[string]string{"JOIN": "abc123"}}) != nil || again
			}
		}
	}
	all()
	status(t, c, i.ID, StatusOK)
	_, err := c.DeleteHost(b.ID)
	refused(t, err, "还装着 集群")

	if _, err := c.Change(i.ID, Request{Hosts: map[string][]string{"worker": {w.ID}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, h := range []*Host{a, w, a, a, w, w} { // 下发、初始化、加入、重启
		if task := do(t, c, h, proto.Result{}); task == nil || task.Env["HIOPS_REMOVED"] != "10.0.0.2" {
			t.Fatalf("%s %+v", h.Name, task)
		}
	}
	if got := finish(t, c, a, b, w); !slices.Equal(got, []string{"run restart@a", "http@a", "run reset@b", "clean@b"}) {
		t.Fatal(got)
	}
	i = status(t, c, i.ID, StatusOK)
	if len(i.Hosts["worker"]) != 1 {
		t.Fatal(i.Hosts)
	}
	if _, err := c.DeleteHost(b.ID); err != nil {
		t.Fatal("去掉以后应该能删", err)
	}

	// w 坏了：不勾“不管离线的”不让卸载；勾了只清理在线的。
	online(t, c, w.ID, false)
	_, err = c.Uninstall(i.ID, false, "admin")
	refused(t, err, "w（10.0.0.3） 离线")
	if _, err := c.Uninstall(i.ID, true, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := finish(t, c, a, w); !slices.Equal(got, []string{"run reset@a", "clean@a"}) {
		t.Fatal(got)
	}
	status(t, c, i.ID, StatusRemoved)
	_, err = c.Check(i.ID, "admin")
	refused(t, err, "已经卸载")
}

// 换机器换到一半停下，再改回来或卸载时，两边的机器都要清理。
func TestCleanAfterHalfwayChange(t *testing.T) {
	c := open(t)
	a, b := host(t, c, "a", "10.0.0.1"), host(t, c, "b", "10.0.0.2")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	i := install(t, c, Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}}})
	for do(t, c, a, proto.Result{Outputs: map[string]string{"JOIN": "abc123"}}) != nil {
	}
	if _, err := c.Change(i.ID, Request{Hosts: map[string][]string{"master": {b.ID}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	do(t, c, b, proto.Result{})
	do(t, c, b, proto.Result{Error: "装不上"})
	i = status(t, c, i.ID, StatusFailed)
	if got := i.Machines(); !slices.Equal(got, []string{b.ID}) {
		t.Fatal(got)
	}
	if _, err := c.Uninstall(i.ID, false, "admin"); err != nil {
		t.Fatal(err)
	}
	got := finish(t, c, a, b)
	slices.Sort(got)
	if !slices.Equal(got, []string{"clean@a", "clean@b", "run reset@a", "run reset@b"}) {
		t.Fatal(got)
	}
	status(t, c, i.ID, StatusRemoved)
}

// 改设置改到一半没成：能改回上次装好的样子。别人已经改过的，不能照着旧页面盖掉。
func TestBack(t *testing.T) {
	c := open(t)
	a, b := host(t, c, "a", "10.0.0.1"), host(t, c, "b", "10.0.0.2")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	addPackage(t, c, fmt.Sprintf(cluster, "1.1"))
	i := install(t, c, Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}}})
	join := proto.Result{Outputs: map[string]string{"JOIN": "abc123"}}
	for do(t, c, a, join) != nil {
	}
	i = status(t, c, i.ID, StatusOK)
	password, first := i.Params["ADMIN_PASSWORD"], i.Last.ID
	_, err := c.Change(i.ID, Request{Back: true}, "admin")
	refused(t, err, "不用改回去")
	_, err = c.Change(i.ID, Request{Version: "1.1", Hosts: map[string][]string{"master": {a.ID, b.ID}}}, "admin")
	refused(t, err, "分两次做")

	if i, err = c.Change(i.ID, Request{Params: map[string]string{"PORT": "7443", "ADMIN_PASSWORD": "Changed-1"}, Hosts: map[string][]string{"master": {b.ID}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	do(t, c, b, proto.Result{})
	do(t, c, b, proto.Result{Error: "装不上"})
	i = status(t, c, i.ID, StatusFailed)
	if _, v, err := c.Secret(i.ID, "ADMIN_PASSWORD"); err != nil || v != "Changed-1" || !i.CanBack() {
		t.Fatal("没做完时，看到的是正在改成的", v, err)
	}
	_, err = c.Change(i.ID, Request{Base: first}, "admin")
	refused(t, err, "有人改过")
	if i, err = c.Change(i.ID, Request{Back: true, Base: i.Last.ID}, "admin"); err != nil {
		t.Fatal(err)
	}
	if p := i.Last.Params; i.Last.Action != ActionUpdate || p["PORT"] != "6443" || p["ADMIN_PASSWORD"] != password || !slices.Equal(i.Last.Hosts["master"], []string{a.ID}) {
		t.Fatalf("%+v", i.Last)
	}
	got := finish(t, c, a, b)
	if !slices.Contains(got, "run reset@b") || slices.Contains(got, "run reset@a") {
		t.Fatal("装到一半的那台要清理", got)
	}
	status(t, c, i.ID, StatusOK)
}

// 卸载以后照原来的再装一次：数据还在，密码不能变。
func TestInstallAgain(t *testing.T) {
	c := open(t)
	a := host(t, c, "a", "10.0.0.1")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	r := Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}}}
	old := install(t, c, r)
	for do(t, c, a, proto.Result{Outputs: map[string]string{"JOIN": "abc123"}}) != nil {
	}
	if _, err := c.Uninstall(old.ID, false, "admin"); err != nil {
		t.Fatal(err)
	}
	finish(t, c, a)
	old = status(t, c, old.ID, StatusRemoved)
	r.Like, r.Params = old.ID, map[string]string{"PORT": "7443"}
	i := install(t, c, r)
	if p := i.Last.Params; p["ADMIN_PASSWORD"] != old.Params["ADMIN_PASSWORD"] || p["PORT"] != "7443" {
		t.Fatal(p)
	}
}

// 重新上传过安装包：重试用新的内容，步骤对不上就说清楚。
func TestRetryWithNewPackage(t *testing.T) {
	c := open(t)
	a := host(t, c, "a", "10.0.0.1")
	replace := func(yaml string) {
		t.Helper()
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "package.yaml"), []byte(yaml), 0o600)
		if _, err := c.AddPackage(dir, "admin", true); err != nil {
			t.Fatal(err)
		}
	}
	replace(service)
	i := install(t, c, Request{Env: a.Env, Name: "服务", Package: "svc", Version: "1", Hosts: map[string][]string{"node": {a.ID}}})
	do(t, c, a, proto.Result{})
	do(t, c, a, proto.Result{Error: "写错了"})
	replace(strings.Replace(service, "run: install", "run: fixed", 1))
	if _, _, err := c.Retry(i.Last.ID); err != nil {
		t.Fatal(err)
	}
	if task := do(t, c, a, proto.Result{Error: "还是不对"}); task.Script != "fixed" {
		t.Fatal(task.Script)
	}
	replace(strings.Replace(service, "check:", "  - {name: 多一步, run: more}\ncheck:", 1))
	_, _, err := c.Retry(i.Last.ID)
	refused(t, err, "从头再做")
	if _, err := c.Change(i.ID, Request{}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := finish(t, c, a); !slices.Contains(got, "run more@a") {
		t.Fatal(got)
	}
}

func TestForgetAndRename(t *testing.T) {
	c := open(t)
	a := host(t, c, "a", "10.0.0.1")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	r := Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}}}
	i := install(t, c, r)
	_, err := c.Forget(i.ID)
	refused(t, err, "正在安装")
	c.Stop(i.Last.ID)
	if _, err := c.Forget(i.ID); err != nil {
		t.Fatal(err)
	}
	status(t, c, i.ID, StatusForgotten) // 机器上的东西没动，不能说成已卸载
	other := install(t, c, r)           // 名字空出来了
	r.Name = "另一套"
	install(t, c, r)
	refused(t, c.Rename(other.ID, "另一套"), "已经有叫")
	if err := c.Rename(other.ID, "改过的"); err != nil {
		t.Fatal(err)
	}
	removed, _ := c.Installs(a.Env, true)
	left, _ := c.Installs(a.Env, false)
	if len(removed) != 1 || len(left) != 2 {
		t.Fatal(len(removed), len(left))
	}
}

// 平台重启后接着做：状态都在数据库里。
func TestReopen(t *testing.T) {
	c := open(t)
	a := host(t, c, "a", "10.0.0.1")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	i := install(t, c, Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}}})
	task, _, _ := c.Claim(a, nil)
	c.Close()
	c, err := Open(c.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if again, cancel, err := c.Claim(a, []int64{task.ID}); again != nil || cancel != nil || err != nil {
		t.Fatal("机器还在做，不用管", again, cancel, err)
	}
	if err := c.Finish(a, task.ID, proto.Result{}); err != nil {
		t.Fatal(err)
	}
	for do(t, c, a, proto.Result{Outputs: map[string]string{"JOIN": "abc123"}}) != nil {
	}
	status(t, c, i.ID, StatusOK)
}

func TestLogs(t *testing.T) {
	c := open(t)
	a, b := host(t, c, "a", "10.0.0.1"), host(t, c, "b", "10.0.0.2")
	addPackage(t, c, fmt.Sprintf(cluster, "1.0"))
	install(t, c, Request{Env: a.Env, Name: "集群", Package: "k8s", Version: "1.0", Hosts: map[string][]string{"master": {a.ID}}})
	task, _, _ := c.Claim(a, nil)
	if l, err := c.ReadLog(task.ID, 0, 0); err != nil || l.Text != "" {
		t.Fatal("还没有日志时是空的", l, err)
	}
	if _, err := c.AppendLog(b, task.ID, 1, 0, []byte("冒名")); err == nil {
		t.Fatal("别的机器不能写")
	}
	n, err := c.AppendLog(a, task.ID, 1, 0, []byte("第一行\n第二"))
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := c.AppendLog(a, task.ID, 1, 0, []byte("第一行\n第二")); again != n {
		t.Fatal("重复发的不该再写", again, n)
	}
	if n, err = c.AppendLog(a, task.ID, 1, n, []byte("行\n")); err != nil {
		t.Fatal(err)
	}
	l, err := c.ReadLog(task.ID, 0, 0)
	if err != nil || l.Text != "第一行\n第二行\n" || l.Next != n || l.Size != n {
		t.Fatal(l, err)
	}
	if l, _ := c.ReadLog(task.ID, 1, -12); l.Text != "第二行\n" {
		t.Fatalf("%q", l.Text)
	}
	long := strings.Repeat("一二三四五六七八九十\n", 20000)
	for at := n; len(long) > 0; {
		k := min(len(long), 100000)
		at, _ = c.AppendLog(a, task.ID, 1, at, []byte(long[:k]))
		long = long[k:]
	}
	var got strings.Builder
	for from := int64(0); ; {
		l, err := c.ReadLog(task.ID, 0, from)
		if err != nil {
			t.Fatal(err)
		}
		if got.WriteString(l.Text); l.Next == l.Size {
			break
		}
		from = l.Next
	}
	if s := got.String(); strings.Contains(s, "�") || strings.Count(s, "\n") != 20002 {
		t.Fatal("分段读不能切坏汉字", strings.Count(s, "\n"))
	}
}

// 端口只在头一回用到时查：换了端口、加了机器都要查，已经是自己占着的不查。
func TestPorts(t *testing.T) {
	c := open(t)
	a, b := host(t, c, "a", "10.0.0.1"), host(t, c, "b", "10.0.0.2")
	addPackage(t, c, `
name: es
version: 1.0
hosts: [{role: node, max: 3}]
params:
  - {name: PORT, title: 端口, type: port, default: 9200}
  - {name: INNER, title: 内部端口, type: port, default: 9300}
  - {name: DB_PORT, title: 数据库端口, type: port, from: pg.PORT, default: 5432}
install:
  - {name: 装, run: x}
`)
	ports := func(h *Host, res proto.Result) (out []int) {
		t.Helper()
		task := do(t, c, h, res)
		if task == nil || task.Kind != proto.Prepare {
			t.Fatalf("%+v", task)
		}
		for _, p := range task.Ports {
			out = append(out, p.Port)
		}
		return out
	}
	on := func(ids ...string) map[string][]string { return map[string][]string{"node": ids} }
	i := install(t, c, Request{Env: a.Env, Name: "搜索", Package: "es", Version: "1.0", Hosts: on(a.ID)})
	if got := ports(a, proto.Result{Error: "9200 被占了"}); !slices.Equal(got, []int{9200, 9300}) {
		t.Fatal(got)
	}
	if _, _, err := c.Retry(i.Last.ID); err != nil {
		t.Fatal(err)
	}
	if got := ports(a, proto.Result{}); !slices.Equal(got, []int{9200, 9300}) {
		t.Fatal("没通过的下次还要查", got)
	}
	finish(t, c, a)
	if _, err := c.Change(i.ID, Request{Hosts: on(a.ID, b.ID), Params: map[string]string{"INNER": "9400"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := ports(a, proto.Result{}); !slices.Equal(got, []int{9400}) {
		t.Fatal("只查换了的", got)
	}
	if got := ports(b, proto.Result{}); !slices.Equal(got, []int{9200, 9400}) {
		t.Fatal("新加的机器都要查", got)
	}
}
