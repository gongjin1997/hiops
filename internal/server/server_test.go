package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"hiops/internal/agent"
	"hiops/internal/core"
)

// site 是一个开着的平台，可以关掉再在同一个地址开起来。
type site struct {
	t      *testing.T
	dir    string
	addr   string
	url    string
	env    string
	core   *core.Core
	http   *httptest.Server
	client *http.Client
}

func newSite(t *testing.T) *site {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	s := &site{t: t, dir: t.TempDir(), addr: "127.0.0.1:0", client: &http.Client{Jar: jar}}
	s.start(Options{Version: "test"})
	t.Cleanup(func() { s.stop() })
	data, err := os.ReadFile(s.core.InitialPasswordFile())
	if err != nil {
		t.Fatal(err)
	}
	initial := strings.TrimSpace(string(data))
	s.ok("POST", "/api/login", map[string]string{"username": "admin", "password": initial}, nil)
	s.ok("POST", "/api/me/password", map[string]string{"old": initial, "password": "Better-pass-1"}, nil)
	var me struct{ Envs []core.Env }
	s.ok("GET", "/api/me", nil, &me)
	s.env = me.Envs[0].ID
	return s
}

func (s *site) start(o Options) {
	s.t.Helper()
	var err error
	if s.core, err = core.Open(s.dir); err != nil {
		s.t.Fatal(err)
	}
	h, err := New(s.core, o)
	if err != nil {
		s.t.Fatal(err)
	}
	l, err := net.Listen("tcp", s.addr)
	if err != nil {
		s.t.Fatal(err)
	}
	s.http = &httptest.Server{Listener: l, Config: &http.Server{Handler: h}}
	s.http.Start()
	s.addr, s.url = l.Addr().String(), s.http.URL
}

func (s *site) stop() {
	s.http.CloseClientConnections()
	s.http.Config.Close()
	s.core.Close()
}

// call 发一次请求，返回状态码和内容。
func (s *site) call(method, path string, in any) (int, string) {
	s.t.Helper()
	var body io.Reader
	switch v := in.(type) {
	case nil:
	case io.Reader:
		body = v
	default:
		data, _ := json.Marshal(v)
		body = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, s.url+path, body)
	req.Header.Set("X-Hiops", "1")
	res, err := s.client.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(data)
}

func (s *site) ok(method, path string, in, out any) {
	s.t.Helper()
	code, text := s.call(method, path, in)
	if code != 200 {
		s.t.Fatalf("%s %s 返回 %d：%s", method, path, code, text)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(text), out); err != nil {
			s.t.Fatal(err, text)
		}
	}
}

func (s *site) refused(method, path string, in any, code int, text string) {
	s.t.Helper()
	got, body := s.call(method, path, in)
	if got != code || !strings.Contains(body, text) {
		s.t.Fatalf("%s %s 应该返回 %d 并提到 %q，实际 %d：%s", method, path, code, text, got, body)
	}
}

// node 是一台接进来的机器，跑的是真的节点程序，只是和测试在同一个进程里。
type node struct {
	s    *site
	dir  string
	id   string
	stop func()
}

func (s *site) node(name string) *node {
	s.t.Helper()
	var token struct{ Token string }
	s.ok("POST", "/api/hosts/join", map[string]string{"env": s.env}, &token)
	n := &node{s: s, dir: s.t.TempDir()}
	a, _, err := agent.Join(context.Background(), n.dir, agent.Config{Server: s.url}, token.Token, name, "")
	if err != nil {
		s.t.Fatal(err)
	}
	n.id = a.Config.ID
	n.start()
	s.t.Cleanup(func() { n.stop() })
	return n
}

func (n *node) start() {
	n.s.t.Helper()
	a, err := agent.Load(n.dir)
	if err != nil {
		n.s.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		a.Run(ctx)
	}()
	n.stop = func() { cancel(); <-ended }
	if err := a.WaitOnline(5 * time.Second); err != nil {
		n.s.t.Fatal(err)
	}
}

// pkg 把几个文件写成安装包，走上传接口加进库里，已经有的替换掉。
func (s *site) pkg(files map[string]string) {
	s.t.Helper()
	dir := s.t.TempDir()
	for name, text := range files {
		file := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(file), 0o755)
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			s.t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := build(dir, &buf); err != nil {
		s.t.Fatal(err)
	}
	s.ok("POST", "/api/packages?replace=1", &buf, nil)
}

func (s *site) install(r core.Request) string {
	s.t.Helper()
	r.Env = s.env
	var out struct{ ID string }
	s.ok("POST", "/api/installs", r, &out)
	return out.ID
}

func (s *site) get(id string) *installDetail {
	s.t.Helper()
	var d installDetail
	s.ok("GET", "/api/installs/"+id, nil, &d)
	return &d
}

// wait 等执行结束，状态要对得上。
func (s *site) wait(id, want string) *installDetail {
	s.t.Helper()
	for range 600 {
		if d := s.get(id); d.Status != core.StatusRunning {
			if d.Status != want && (want != core.StatusOK || d.Status != statusInstalled) {
				s.t.Fatalf("状态是 %s，应该是 %s\n%s", d.Status, want, s.logs(d))
			}
			return d
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.t.Fatalf("一直没做完\n%s", s.logs(s.get(id)))
	return nil
}

func (s *site) log(task int64) string {
	s.t.Helper()
	var l core.Log
	s.ok("GET", fmt.Sprintf("/api/tasks/%d/log", task), nil, &l)
	return l.Text
}

func (s *site) logs(d *installDetail) string {
	var b strings.Builder
	for _, t := range d.Run.Tasks {
		fmt.Fprintf(&b, "【%s @ %s】%s %s\n%s\n", d.Run.Steps[t.Step].Name, t.HostName, t.Status, t.Error, s.log(t.ID))
	}
	return b.String()
}

// eventually 等一件事成立。
func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 500 {
		if f() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("没等到：" + what)
}

func contains(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Fatalf("没有 %q：\n%s", w, text)
		}
	}
}

// 从装到卸走一遍：脚本、模板文件、密码遮住、写出的值、后台服务、输出、导出。
func TestInstall(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	a, b := s.node("node-a"), s.node("node-b")
	work := t.TempDir()
	s.pkg(map[string]string{
		"package.yaml": `
name: web
title: 网站
version: 1.0.0
hosts: [{role: web, title: 网站, max: 2}]
params:
  - {name: PASSWORD, title: 密码, type: password, generate: true}
  - {name: GREETING, title: 问候, default: "你好 $HOME"}
  - {name: WORK, title: 目录}
install:
  - name: 写文件
    run: |
      echo "密码是 $PASSWORD，第 $HIOPS_INDEX 台"
      mkdir -p "$WORK/$HIOPS_HOSTNAME"
      cp conf/app.conf "$WORK/$HIOPS_HOSTNAME/"
      ./bin/tool.sh
      stat -c '%a %n' conf/app.conf conf/app.conf.tpl bin/tool.sh .
      echo "TOKEN=tok-$HIOPS_INDEX" >> "$HIOPS_OUTPUT"
      echo "这行不对" >> "$HIOPS_OUTPUT"
  - name: 起后台服务
    first: true
    run: |
      while :; do echo tick; echo x >> "$WORK/ticks"; sleep 0.05; done &
      echo $! > "$WORK/pid"
      echo "口令 $TOKEN"
uninstall:
  - {name: 停服务, first: true, run: 'kill $(cat "$WORK/pid")'}
check:
  - {name: 服务在跑, first: true, run: 'kill -0 $(cat "$WORK/pid")', timeout: 5s}
outputs:
  - {name: URL, title: 地址, value: "http://${HIOPS_FIRST}/"}
  - {name: PASSWORD, title: 密码, value: "${PASSWORD}"}
  - {name: TOKEN, title: 口令, value: "${TOKEN}", secret: true}
`,
		"conf/app.conf.tpl": "greeting=${GREETING}\npassword=${PASSWORD}\nother=${UNKNOWN} $HOME\nhosts=${HIOPS_HOSTS_WEB}\n",
		"bin/tool.sh":       "#!/bin/sh\necho 工具能执行\n",
	})
	id := s.install(core.Request{Name: "官网", Package: "web", Version: "1.0.0", Hosts: map[string][]string{"web": {a.id, b.id}}, Params: map[string]string{"WORK": work}})
	d := s.wait(id, core.StatusOK)

	var secret struct{ Value string }
	s.ok("POST", "/api/installs/"+id+"/secret", map[string]string{"name": "PASSWORD"}, &secret)
	if len(secret.Value) != 16 {
		t.Fatal(secret)
	}
	conf, err := os.ReadFile(filepath.Join(work, "node-b", "app.conf"))
	if want := "greeting=你好 $HOME\npassword=" + secret.Value + "\nother=${UNKNOWN} $HOME\nhosts=127.0.0.1 127.0.0.1\n"; err != nil || string(conf) != want {
		t.Fatalf("%v\n%s\n应该是\n%s", err, conf, want)
	}
	logs := s.logs(d)
	contains(t, logs, "密码是 ******，第 0 台", "密码是 ******，第 1 台", "工具能执行", "这行不对", "口令 ******", "✓ 正常",
		"600 conf/app.conf\n644 conf/app.conf.tpl\n755 bin/tool.sh\n755 .") // 填进了密码的只有 root 能读，其他的别的用户也能用
	for _, dir := range []string{a.dir, filepath.Join(a.dir, "installs"), filepath.Join(a.dir, "installs", id)} {
		if info, _ := os.Stat(dir); info.Mode().Perm()&0o011 != 0o011 {
			t.Fatal("别的用户要能走进工作目录", dir, info.Mode())
		}
	}
	if strings.Contains(logs, secret.Value) || strings.Contains(logs, "tok-") {
		t.Fatal("日志里漏了密码", logs)
	}
	if d.Address != "http://127.0.0.1/" || d.Params["PASSWORD"] != "" || d.Params["WORK"] != work || len(d.Outputs) != 3 || d.Outputs[2].Value != "" || !d.Outputs[2].Secret {
		t.Fatalf("%+v", d)
	}
	// 忘了改输出的后台服务，脚本结束以后还要活着。
	size := func() int64 { i, _ := os.Stat(filepath.Join(work, "ticks")); return i.Size() }
	before := size()
	eventually(t, "后台服务还在写", func() bool { return size() > before+10 })

	code, csv := s.call("GET", "/api/export.csv?env="+s.env, nil)
	if contains(t, csv, "\ufeff交付清单\n", "环境,默认环境\n", "官网,网站,1.0.0,正常", "地址：http://127.0.0.1/", "密码：（密码，在平台上看）", "\nnode-a,127.0.0.1,", "分区 "); code != 200 || strings.Contains(csv, secret.Value) {
		t.Fatal(csv)
	}
	s.ok("POST", "/api/installs/"+id+"/uninstall", nil, nil)
	s.wait(id, core.StatusRemoved)
	if left, _ := os.ReadDir(filepath.Join(a.dir, "installs")); len(left) != 0 {
		t.Fatal("卸载后工作目录应该清掉", left)
	}
	var list []installRow
	s.ok("GET", "/api/installs?env="+s.env+"&removed=1", nil, &list)
	if len(list) != 1 || list[0].Name != "官网" || len(list[0].Hosts) != 2 {
		t.Fatalf("%+v", list)
	}
	var h hostDetail
	if s.ok("GET", "/api/hosts/"+b.id, nil, &h); h.Name != "node-b" || len(h.Software) != 0 || len(h.Runs) != 2 || h.Runs[0].Action != core.ActionUninstall || h.Runs[1].InstallID != id {
		t.Fatalf("%+v", h)
	}
}

// 状态说实话：检查没过看得出来，自己好了也看得出来；机器离线、没写检查的不说成正常。
func TestHealth(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	n := s.node("n1")
	alive := filepath.Join(t.TempDir(), "alive")
	s.pkg(map[string]string{"package.yaml": "name: svc\nversion: 1\nparams: [{name: FILE}]\ninstall:\n  - {name: 装, run: touch $FILE}\ncheck:\n  - {name: 活着, run: cat $FILE}\n  - {name: 别的都好, run: echo}\n"})
	s.pkg(map[string]string{"package.yaml": "name: plain\nversion: 1\ninstall:\n  - {name: 装, run: echo}\n"})
	on := map[string][]string{"node": {n.id}}
	id := s.install(core.Request{Name: "服务", Package: "svc", Version: "1", Hosts: on, Params: map[string]string{"FILE": alive}})
	d := s.wait(id, core.StatusOK)
	if d.CheckedAt == nil || d.Status != core.StatusOK {
		t.Fatalf("%+v", d.installRow)
	}
	os.Remove(alive)
	s.ok("POST", "/api/installs/"+id+"/check", nil, nil)
	d = s.wait(id, core.StatusUnhealthy)
	if len(d.Run.Tasks) != 2 || d.Run.Tasks[0].Error == "" || d.Run.Tasks[1].Status != core.TaskSuccess {
		t.Fatal(s.logs(d))
	}
	var h hostDetail
	if s.ok("GET", "/api/hosts/"+n.id, nil, &h); len(h.Software) != 1 || h.Software[0].Status != core.StatusUnhealthy || h.Runs[0].Status != core.RunFailed {
		t.Fatalf("%+v", h)
	}
	var events []core.Event
	if s.ok("GET", "/api/events", nil, &events); events[1].Action != "检查" || events[1].User != "admin" || events[0].Action != "检查没过" {
		t.Fatalf("%+v", events[:2])
	}
	os.WriteFile(alive, nil, 0o600)
	if err := s.core.Patrol(0); err != nil {
		t.Fatal(err)
	}
	eventually(t, "自己恢复正常", func() bool { return s.get(id).Status == core.StatusOK })

	plain := s.get(s.install(core.Request{Name: "没写检查", Package: "plain", Version: "1", Hosts: on}))
	if d := s.wait(plain.ID, core.StatusOK); d.Status != statusInstalled || d.CheckedAt != nil {
		t.Fatalf("%+v", d.installRow)
	}
	srv := &Server{core: s.core}
	i, _ := s.core.Install(id)
	lib, _ := srv.library()
	if row, _, err := srv.row(i, lib["svc"], map[string]core.Host{n.id: {Name: "n1"}}); err != nil || row.Status != statusOffline {
		t.Fatal(row, err)
	}
}

const script = `
name: job
version: %s
params: [{name: WORK, title: 目录}]
install:
  - {name: 做, run: '%s'}
`

// 写安装包的人改好脚本重新上传：重试用新的脚本，从头再做连步骤也用新的。
func TestFixPackageAndRetry(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	n := s.node("n1")
	files := map[string]string{
		"package.yaml": "name: app\nversion: 1\ninstall:\n  - {name: 装, run: ./do.sh}\n",
		"do.sh":        "echo 旧脚本; exit 1\n",
	}
	s.pkg(files)
	id := s.install(core.Request{Name: "应用", Package: "app", Version: "1", Hosts: map[string][]string{"node": {n.id}}})
	d := s.wait(id, core.StatusFailed)
	contains(t, s.logs(d), "旧脚本")

	files["do.sh"] = "echo 新脚本\n"
	s.pkg(files)
	s.ok("POST", "/api/runs/"+d.Run.ID+"/retry", nil, nil)
	contains(t, s.logs(s.wait(id, core.StatusOK)), "新脚本")

	files["package.yaml"] += "  - {name: 新加的一步, run: echo 多做一步}\n"
	s.pkg(files)
	s.ok("PUT", "/api/installs/"+id, core.Request{Version: "1"}, nil)
	contains(t, s.logs(s.wait(id, core.StatusOK)), "新加的一步", "多做一步")
}

// 停止要连脚本拉起的子进程一起停；停了能重试。
func TestStop(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	a := s.node("node-a")
	work := t.TempDir()
	s.pkg(map[string]string{"package.yaml": fmt.Sprintf(script, "1", `touch $WORK/started; [ -f $WORK/go ] || { sleep 300 & echo $! > $WORK/child; wait; }`)})
	id := s.install(core.Request{Name: "活", Package: "job", Version: "1", Hosts: map[string][]string{"node": {a.id}}, Params: map[string]string{"WORK": work}})
	eventually(t, "脚本开始", func() bool { _, err := os.Stat(filepath.Join(work, "child")); return err == nil })
	run := s.get(id).Run.ID
	begin := time.Now()
	s.ok("POST", "/api/runs/"+run+"/stop", nil, nil)
	d := s.wait(id, core.StatusFailed)
	if d.Run.Status != core.RunStopped || time.Since(begin) > 3*time.Second {
		t.Fatal(d.Run.Status, time.Since(begin))
	}
	child, _ := os.ReadFile(filepath.Join(work, "child"))
	eventually(t, "子进程也停了", func() bool {
		stat, err := os.ReadFile("/proc/" + strings.TrimSpace(string(child)) + "/stat")
		return err != nil || strings.Contains(string(stat), ") Z ")
	})
	os.WriteFile(filepath.Join(work, "go"), nil, 0o600)
	s.ok("POST", "/api/runs/"+run+"/retry", nil, nil)
	if d = s.wait(id, core.StatusOK); d.Run.Tasks[1].Attempt != 2 {
		t.Fatalf("%+v", d.Run.Tasks)
	}
	s.refused("POST", "/api/runs/"+run+"/nothing", nil, 404, "没有这个操作")
}

// 超时的脚本要停掉，说清楚是超时。
func TestTimeout(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	a := s.node("node-a")
	s.pkg(map[string]string{"package.yaml": "name: slow\nversion: 1\ninstall:\n  - {name: 慢, run: sleep 60, timeout: 1s}\n  - {name: 后面的, run: echo}\n"})
	id := s.install(core.Request{Name: "慢", Package: "slow", Version: "1", Hosts: map[string][]string{"node": {a.id}}})
	d := s.wait(id, core.StatusFailed)
	if d.Run.Tasks[1].Error != "超过 1 秒还没做完，已停掉" || d.Run.Tasks[2].Status != core.TaskWaiting {
		t.Fatalf("%+v", d.Run.Tasks)
	}
}

// 进度条只写回车不换行，也要马上看得到；下载下来的日志不带换颜色的控制符。
func TestLiveLog(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	a := s.node("node-a")
	work := t.TempDir()
	s.pkg(map[string]string{"package.yaml": fmt.Sprintf(script, "1", `printf "\033[32m开始\033[0m\n10%%\r50%%\r"; while [ ! -f $WORK/go ]; do sleep 0.05; done; echo 100%`)})
	id := s.install(core.Request{Name: "活", Package: "job", Version: "1", Hosts: map[string][]string{"node": {a.id}}, Params: map[string]string{"WORK": work}})
	task := s.get(id).Run.Tasks[1].ID
	eventually(t, "看到进度", func() bool { return strings.HasSuffix(s.log(task), "\x1b[32m开始\x1b[0m\n10%\r50%\r") })
	os.WriteFile(filepath.Join(work, "go"), nil, 0o600)
	s.wait(id, core.StatusOK)
	if code, text := s.call("GET", fmt.Sprintf("/api/tasks/%d/log.txt?attempt=1", task), nil); code != 200 || text != "开始\n10%\r50%\r100%\n" {
		t.Fatalf("%d %q", code, text)
	}
}

// 平台重启时机器上的活接着做，日志和结果都不丢。
func TestPlatformRestart(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	a := s.node("node-a")
	work := t.TempDir()
	s.pkg(map[string]string{"package.yaml": fmt.Sprintf(script, "1", `echo 开始; touch $WORK/started; while [ ! -f $WORK/go ]; do sleep 0.05; done; echo 结束`)})
	id := s.install(core.Request{Name: "活", Package: "job", Version: "1", Hosts: map[string][]string{"node": {a.id}}, Params: map[string]string{"WORK": work}})
	eventually(t, "脚本开始", func() bool { _, err := os.Stat(filepath.Join(work, "started")); return err == nil })
	s.stop()
	os.WriteFile(filepath.Join(work, "go"), nil, 0o600)
	time.Sleep(200 * time.Millisecond) // 让它在平台关着的时候做完
	s.start(Options{Version: "test"})
	d := s.wait(id, core.StatusOK)
	contains(t, s.log(d.Run.Tasks[1].ID), "开始\n结束\n")
}

// 节点程序中途没了：重新起来后报失败，点重试接着做。
func TestAgentRestart(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	a := s.node("node-a")
	work := t.TempDir()
	s.pkg(map[string]string{"package.yaml": fmt.Sprintf(script, "1", `touch $WORK/started; [ -f $WORK/go ] || sleep 300`)})
	id := s.install(core.Request{Name: "活", Package: "job", Version: "1", Hosts: map[string][]string{"node": {a.id}}, Params: map[string]string{"WORK": work}})
	eventually(t, "脚本开始", func() bool { _, err := os.Stat(filepath.Join(work, "started")); return err == nil })
	a.stop()
	os.WriteFile(filepath.Join(work, "go"), nil, 0o600)
	a.start()
	d := s.wait(id, core.StatusFailed)
	contains(t, d.Run.Tasks[1].Error, "重启了")
	s.ok("POST", "/api/runs/"+d.Run.ID+"/retry", nil, nil)
	s.wait(id, core.StatusOK)
}

// 大文件下到一半断线，接着下，不从头来。很久以前没下完、再也用不上的要清掉。
func TestResumeDownload(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	target, broke := s.addr, atomic.Int32{}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, "http://"+target+r.URL.String(), r.Body)
		req.Header = r.Header
		res, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		defer res.Body.Close()
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(res.StatusCode)
		if res.ContentLength > 3<<20 && broke.Add(1) == 1 {
			io.CopyN(w, res.Body, 3<<20)
			panic(http.ErrAbortHandler)
		}
		io.Copy(w, res.Body)
	}))
	t.Cleanup(proxy.Close) // 在节点程序停了以后才关，不然要等它挂着的请求
	real := s.url
	s.url = proxy.URL
	a := s.node("node-a")
	s.url = real
	old, recent := filepath.Join(a.dir, "files", "old.part"), filepath.Join(a.dir, "files", "recent.part")
	for _, file := range []string{old, recent} {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	os.Chtimes(old, time.Time{}, time.Now().Add(-25*time.Hour))
	big := make([]byte, 8<<20)
	rand.Read(big)
	sum := sha256.Sum256(big)
	s.pkg(map[string]string{"package.yaml": "name: big\nversion: 1\ninstall:\n  - {name: 核对, run: 'echo \"" + hex.EncodeToString(sum[:]) + "  big.bin\" | sha256sum -c'}\n", "big.bin": string(big)})
	d := s.wait(s.install(core.Request{Name: "大", Package: "big", Version: "1", Hosts: map[string][]string{"node": {a.id}}}), core.StatusOK)
	contains(t, s.log(d.Run.Tasks[0].ID), "断了，接着下")
	if broke.Load() != 2 {
		t.Fatal("应该只断一次、再接一次", broke.Load())
	}
	_, gone := os.Stat(old)
	if _, err := os.Stat(recent); !os.IsNotExist(gone) || err != nil {
		t.Fatal("只清很久以前没下完的", gone, err)
	}
}

func TestPermissions(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	var u struct{ Password string }
	s.ok("POST", "/api/users", map[string]string{"username": "li.si", "name": "李四", "role": "viewer"}, &u)
	s.refused("GET", "/api/nothing", nil, 404, "没有这个接口")

	jar, _ := cookiejar.New(nil)
	admin := s.client
	s.client = &http.Client{Jar: jar}
	s.refused("GET", "/api/hosts?env="+s.env, nil, 401, "还没登录")
	s.refused("POST", "/api/login", map[string]string{"username": "li.si", "password": "x"}, 400, "用户名或密码不对")
	s.ok("POST", "/api/login", map[string]string{"username": "li.si", "password": u.Password}, nil)
	s.refused("GET", "/api/hosts?env="+s.env, nil, 403, "先改掉初始密码")
	s.ok("POST", "/api/me/password", map[string]string{"old": u.Password, "password": "Better-pass-2"}, nil)
	s.ok("GET", "/api/hosts?env="+s.env, nil, nil)
	s.refused("POST", "/api/hosts/join", map[string]string{"env": s.env}, 403, "你的角色不能")
	s.refused("GET", "/api/users", nil, 403, "你的角色不能")

	// 别的网站借着登录状态发来的请求带不上这个头。
	req, _ := http.NewRequest("POST", s.url+"/api/logout", nil)
	res, err := s.client.Do(req)
	if err != nil || res.StatusCode != 403 {
		t.Fatal(res.StatusCode, err)
	}
	s.ok("POST", "/api/logout", nil, nil)
	s.refused("GET", "/api/me", nil, 401, "还没登录")

	s.client = admin
	for _, path := range []string{"/agent/poll", "/agent/tasks/1/log", "/agent/tasks/1/done"} {
		s.refused("POST", path, map[string]any{}, 401, "不认识这台机器")
	}
	s.refused("GET", "/agent/files/"+strings.Repeat("a", 64), nil, 401, "不认识这台机器")
	var events []core.Event
	s.ok("GET", "/api/events?search=li.si", nil, &events)
	if len(events) != 4 || events[3].Action != "新建用户" || events[2].Action != "登录失败" {
		t.Fatalf("%+v", events)
	}
}

func TestSample(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.ok("POST", "/api/sample", nil, nil)
	var all []core.Package
	s.ok("GET", "/api/packages", nil, &all)
	if len(all) != 2 || all[0].Name != "demo-store" || all[1].Name != "demo-app" {
		t.Fatal(len(all))
	}
	// 下载下来再传回去，还是同一个包
	code, data := s.call("GET", "/api/packages/demo-app/1.0.0/download", nil)
	if code != 200 {
		t.Fatal(code, data)
	}
	var again core.Package
	s.ok("POST", "/api/packages?replace=1", strings.NewReader(data), &again)
	if again.Name != "demo-app" || again.Digest != all[1].Digest || len(again.Files) != len(all[1].Files) {
		t.Fatalf("%+v\n%+v", again, all[1])
	}
	s.refused("GET", "/api/packages/demo-app/9/download", nil, 404, "没有 demo-app 9")
	// 平台上的文件坏了，不能让人以为下完了
	os.RemoveAll(filepath.Join(s.dir, "blobs"))
	if res, err := s.client.Get(s.url + "/api/packages/demo-app/1.0.0/download"); err == nil {
		if _, err := io.ReadAll(res.Body); err == nil {
			t.Fatal("没下完也要看得出来")
		}
	}
	s.refused("POST", "/api/packages", strings.NewReader("不是压缩包"), 400, "")
	s.refused("DELETE", "/api/packages/demo-app/9", nil, 404, "没有 demo-app 9")
}

// 接入命令：口令对的给安装脚本，过期的给一段说明原因的脚本。
func TestJoinScript(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	var token struct{ Token string }
	s.ok("POST", "/api/hosts/join", map[string]string{"env": s.env}, &token)
	code, text := s.call("GET", "/join/"+token.Token, nil)
	if contains(t, text, "#!/bin/sh", "server='"+s.url+"'", "token='"+token.Token+"'"); code != 200 {
		t.Fatal(code)
	}
	if _, text := s.call("GET", "/join/x", nil); !strings.Contains(text, "不能用了") || !strings.Contains(text, "exit 1") {
		t.Fatal(text)
	}
	s.refused("GET", "/agent/bin/arm64", nil, 404, "hiops-linux-arm64")
}

// 自签证书：节点程序认接入时给的指纹，指纹不对就不连。
func TestPin(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	h, err := New(s.core, Options{Secure: true})
	if err != nil {
		t.Fatal(err)
	}
	secure := httptest.NewTLSServer(h)
	defer secure.Close()
	sum := sha256.Sum256(secure.Certificate().RawSubjectPublicKeyInfo)
	var token struct{ Token string }
	s.ok("POST", "/api/hosts/join", map[string]string{"env": s.env}, &token)
	join := func(pin string) error {
		_, _, err := agent.Join(context.Background(), t.TempDir(), agent.Config{Server: secure.URL, Pin: pin}, token.Token, "n", "")
		return err
	}
	if err := join(hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	for _, pin := range []string{"", strings.Repeat("0", 64)} {
		if err := join(pin); err == nil || !strings.Contains(err.Error(), "certificate") {
			t.Fatal("指纹不对不该连上", err)
		}
	}
}

// 用 SSH 接入：传上节点程序，口令从标准输入给，不出现在命令行。
func TestJoinOverSSH(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "hiops")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nread -r token\n[ ${#token} -gt 20 ] || exit 3\necho \"收到 $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := newSite(t)
	s.stop()
	s.start(Options{Version: "test", Self: bin})
	addr := sshServer(t, "right", "")
	in := map[string]string{"env": s.env, "server": "http://10.0.0.1:8080/", "address": addr, "user": "root", "password": "right"}
	var out struct{ Output string }
	s.ok("POST", "/api/hosts/ssh", in, &out)
	contains(t, out.Output, "收到 agent join --server http://10.0.0.1:8080 --pin  --token -")
	in["password"] = "wrong"
	s.refused("POST", "/api/hosts/ssh", in, 400, "用户名、密码或私钥不对")
	in["address"] = "127.0.0.1:1"
	s.refused("POST", "/api/hosts/ssh", in, 400, "连不上 127.0.0.1:1")
	in["server"] = "10.0.0.1"
	s.refused("POST", "/api/hosts/ssh", in, 400, "http://IP:端口")
}

// 不是 root 时用 sudo：要密码的先给密码；不要密码的一行都不能多给，不然密码会被当成口令。
func TestJoinWithSudo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "hiops")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nread -r token\n[ ${#token} -gt 20 ] || { echo \"口令不对\" >&2; exit 3; }\necho 接上了\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := newSite(t)
	s.stop()
	s.start(Options{Version: "test", Self: bin})
	in := map[string]string{"env": s.env, "server": "http://10.0.0.1:8080", "user": "ops", "password": "right"}
	var out struct{ Output string }
	for name, script := range map[string]string{
		"要密码":  "#!/bin/sh\n[ \"$1\" != -n ] || exit 1\nread -r p\n[ \"$p\" = right ] || { echo 密码不对 >&2; exit 1; }\nshift 3\nexec \"$@\"\n",
		"不要密码": "#!/bin/sh\n[ \"$1\" != -n ] || exit 0\nshift 3\nexec \"$@\"\n",
	} {
		path := t.TempDir()
		if err := os.WriteFile(filepath.Join(path, "sudo"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		in["address"] = sshServer(t, "right", path+":"+os.Getenv("PATH"))
		if s.ok("POST", "/api/hosts/ssh", in, &out); out.Output != "接上了\n" {
			t.Fatal(name, out.Output)
		}
	}
}

// 在平台上删掉的机器，节点程序会知道；当时离线的，等它连上来就知道。
func TestDeleteHost(t *testing.T) {
	s := newSite(t)
	n, off := s.node("node-1"), s.node("node-2")
	off.stop()
	ended := func(n *node) chan error {
		a, err := agent.Load(n.dir)
		if err != nil {
			t.Fatal(err)
		}
		out := make(chan error, 1)
		go func() { out <- a.Run(context.Background()) }()
		return out
	}
	n.stop()
	left := ended(n)
	eventually(t, "node-1 又在线", func() bool { h, err := s.core.Hosts(s.env); return err == nil && h[0].Online })
	s.ok("DELETE", "/api/hosts/"+n.id, nil, nil)
	s.ok("DELETE", "/api/hosts/"+off.id, nil, nil)
	for _, c := range []chan error{left, ended(off)} {
		select {
		case err := <-c:
			if !errors.Is(err, agent.ErrDeleted) {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("删掉以后节点程序还在跑")
		}
	}
}

// 在同一台机器上再执行一次接入命令，页面上改过的名字留着，不会多出一台。
func TestJoinTwice(t *testing.T) {
	s := newSite(t)
	n := s.node("node-1")
	s.ok("PUT", "/api/hosts/"+n.id, map[string]string{"env": s.env, "name": "db1", "ip": "127.0.0.1"}, nil)
	n.stop()
	var token struct{ Token string }
	s.ok("POST", "/api/hosts/join", map[string]string{"env": s.env}, &token)
	a, who, err := agent.Join(context.Background(), n.dir, agent.Config{Server: s.url}, token.Token, "", "")
	if err != nil || a.Config.ID != n.id || !strings.HasPrefix(who, "db1（127.0.0.1）") {
		t.Fatal(who, err)
	}
	n.start()
	var hosts []struct{ Name string }
	s.ok("GET", "/api/hosts?env="+s.env, nil, &hosts)
	if len(hosts) != 1 || hosts[0].Name != "db1" {
		t.Fatal(hosts)
	}
}

// 临时目录用不了时换下一个，机器上 /tmp 不让执行程序也接得进来。
func TestPickTemp(t *testing.T) {
	cmd := exec.Command("sh", "-c", "set -eu\n"+pickTemp+`echo "$tmp"; rm -f "$tmp"`)
	cmd.Env = append(os.Environ(), "TMPDIR=/没有这个目录")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "/var/tmp/hiops.") {
		t.Fatalf("%v %s", err, out)
	}
}

// sshServer 是只会执行命令的最小 SSH 服务，什么用户都行，只看密码。path 是执行命令时的 PATH，空着用现在的。
func sshServer(t *testing.T, password, path string) string {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if string(p) == password {
			return nil, nil
		}
		return nil, errors.New("不对")
	}}
	config.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go serveSSH(conn, config, path)
		}
	}()
	return l.Addr().String()
}

func serveSSH(conn net.Conn, config *ssh.ServerConfig, path string) {
	_, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for c := range chans {
		ch, reqs, err := c.Accept()
		if err != nil {
			return
		}
		go func() {
			defer ch.Close()
			for r := range reqs {
				r.Reply(r.Type == "exec", nil)
				if r.Type != "exec" {
					continue
				}
				var command struct{ Text string }
				ssh.Unmarshal(r.Payload, &command)
				code := runShell(command.Text, path, ch)
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{uint32(code)}))
				return
			}
		}()
	}
}
