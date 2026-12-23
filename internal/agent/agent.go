// Package agent 是机器上的节点程序：登记，领活，下文件，跑脚本，报结果。
//
// 它只往平台连，不开端口。一次只做一件活。状态都在自己的目录里：
// agent.json 身份，files/ 按内容存的文件，installs/ 每个安装的工作目录，tasks/ 正在做的活。
package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"hiops/internal/proto"
)

// Config 是 agent.json 的内容。
type Config struct {
	Server string `json:"server"`
	Pin    string `json:"pin,omitempty"` // 平台证书公钥的 SHA-256，自签证书靠它认
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

// Agent 是一个运行中的节点程序。
type Agent struct {
	Dir    string
	Config Config
	// Update 为真时，发现平台上的程序不一样就自己换掉重启。
	Update bool

	sum    string
	client *http.Client
	mu     sync.Mutex
	now    *job // 正在做的活
	done   chan struct{}
}

type job struct {
	id     int64
	cancel context.CancelFunc
}

// client 直连平台，不看机器上的代理设置：平台在内网。
func client(timeout time.Duration, pin string) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		MaxIdleConnsPerHost:   4,
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: true, VerifyConnection: verify(pin)},
	}}
}

// verify 认两种证书：机器本来就信任的，或者公钥和接入时给的一致的（自签证书，续期时沿用原来的私钥就行）。
func verify(pin string) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		leaf := cs.PeerCertificates[0]
		sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
		if pin != "" && hex.EncodeToString(sum[:]) == pin {
			return nil
		}
		o := x509.VerifyOptions{DNSName: cs.ServerName, Intermediates: x509.NewCertPool()}
		for _, c := range cs.PeerCertificates[1:] {
			o.Intermediates.AddCert(c)
		}
		_, err := leaf.Verify(o)
		return err
	}
}

func (a *Agent) path(parts ...string) string {
	return filepath.Join(append([]string{a.Dir}, parts...)...)
}

// Load 读已登记过的目录。
func Load(dir string) (*Agent, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	a := &Agent{Dir: dir, done: make(chan struct{}, 1)}
	data, err := os.ReadFile(a.path("agent.json"))
	if err != nil {
		return nil, fmt.Errorf("这台机器还没接入：%w", err)
	}
	if err := json.Unmarshal(data, &a.Config); err != nil {
		return nil, fmt.Errorf("agent.json 内容不对：%w", err)
	}
	a.client = client(0, a.Config.Pin)
	// 目录名别的用户列不出来，但知道路径能进去：安装脚本可能换成软件自己的用户来执行。
	for sub, mode := range map[string]os.FileMode{"": 0o711, "files": 0o700, "installs": 0o711, "tasks": 0o700} {
		if err := errors.Join(os.MkdirAll(a.path(sub), mode), os.Chmod(a.path(sub), mode)); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// Join 登记到平台，写好 agent.json。name 和 ip 可以不给：以前接过的沿用平台上记的，没接过的自动取。
func Join(ctx context.Context, dir string, c Config, token, name, ip string) (*Agent, string, error) {
	c.Server = strings.TrimRight(c.Server, "/")
	u, err := url.Parse(c.Server)
	if err != nil || u.Host == "" {
		return nil, "", fmt.Errorf("平台地址不对：%s", c.Server)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	in := proto.Join{Token: token, Name: name, IP: ip, Facts: Facts()}
	if in.Address, err = localIP(u); err != nil {
		return nil, "", fmt.Errorf("连不上平台 %s：%w", c.Server, err)
	}
	in.Hostname, _ = os.Hostname()
	a := &Agent{Dir: dir, client: client(30*time.Second, c.Pin), Config: c}
	if old, err := os.ReadFile(a.path("agent.json")); err == nil {
		var before Config
		json.Unmarshal(old, &before)
		in.Before = before.ID + "." + before.Secret
	}
	var out proto.Joined
	if err := a.call(ctx, "/agent/join", in, &out); err != nil {
		return nil, "", err
	}
	a.Config.ID, a.Config.Secret = out.ID, out.Secret
	data, _ := json.MarshalIndent(a.Config, "", "  ")
	os.Remove(a.path("online"))
	if err := writeFile(a.path("agent.json"), append(data, '\n'), 0o600); err != nil {
		return nil, "", err
	}
	a, err = Load(dir)
	return a, fmt.Sprintf("%s（%s），环境：%s", out.Name, out.IP, out.Env), err
}

// WaitOnline 等后台的节点程序和平台说上话。
func (a *Agent) WaitOnline(d time.Duration) error {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if _, err := os.Stat(a.path("online")); err == nil {
			return nil
		}
	}
	return errors.New("已登记，但节点程序没连上平台。看日志：journalctl -u hiops-agent -n 50，或者 " + a.path("agent.log"))
}

// localIP 是连平台时用的本机地址，其他机器一般也用它找到这台。
func localIP(u *url.URL) (string, error) {
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443"}[u.Scheme]
		if port == "" {
			port = "80"
		}
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(u.Hostname(), port), 10*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	host, _, err := net.SplitHostPort(conn.LocalAddr().String())
	return host, err
}

// ErrDeleted 是平台上已经删掉这台机器，节点程序该把自己卸了。
var ErrDeleted = errors.New("这台机器已经在平台上删掉")

// refused 是平台明确拒绝的，重试没有用。
type refused struct{ text string }

func (e *refused) Error() string { return e.text }

func (a *Agent) request(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.Config.Server+path, body)
	if err != nil {
		return nil, err
	}
	if a.Config.ID != "" {
		req.Header.Set(proto.Header, a.Config.ID+"."+a.Config.Secret)
	}
	res, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 300 {
		return res, nil
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	var e struct{ Error, Code string }
	if json.Unmarshal(data, &e) != nil || e.Error == "" {
		e.Error = fmt.Sprintf("平台返回 %s", res.Status)
	}
	switch {
	case e.Code == proto.Deleted:
		return nil, ErrDeleted
	case res.StatusCode >= 500:
		return nil, errors.New(e.Error)
	}
	return nil, &refused{e.Error}
}

func (a *Agent) call(ctx context.Context, path string, in, out any) error {
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	res, err := a.request(ctx, http.MethodPost, path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// Run 一直领活做活，直到 ctx 结束，或者平台上删掉了这台机器（返回 ErrDeleted）。
func (a *Agent) Run(ctx context.Context) error {
	if a.Update {
		a.sum = selfSum()
	}
	a.reportInterrupted(ctx)
	var last string
	hello := true
	for wait := time.Second; ctx.Err() == nil; {
		reply, err := a.poll(ctx, hello)
		hello = err != nil
		if errors.Is(err, ErrDeleted) {
			a.stop()
			return err
		}
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			if text := err.Error(); text != last { // 同样的错误只记一次，免得刷满磁盘
				log.Printf("问活没成功，会一直重试：%v", err)
				last = text
			}
			os.Remove(a.path("online"))
			sleep(ctx, wait)
			wait = min(wait*2, 15*time.Second)
			continue
		}
		if last != "" || wait > time.Second {
			log.Print("和平台恢复连接")
		}
		last, wait = "", time.Second
		if _, err := os.Stat(a.path("online")); err != nil {
			writeFile(a.path("online"), nil, 0o600) // 接入命令看到它就知道成了
		}
		a.handle(ctx, reply)
	}
	a.stop()
	return ctx.Err()
}

func (a *Agent) poll(ctx context.Context, hello bool) (*proto.PollReply, error) {
	in := proto.Poll{Known: []int64{}, Facts: Facts(), Sum: a.sum, Hello: hello}
	a.mu.Lock()
	if a.now != nil {
		in.Known = append(in.Known, a.now.id)
	}
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	// 手上的活做完了就别再等，马上问下一件。
	go func() {
		select {
		case <-a.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	var out proto.PollReply
	err := a.call(ctx, "/agent/poll", in, &out)
	if errors.Is(err, context.Canceled) {
		return &proto.PollReply{}, nil
	}
	return &out, err
}

func (a *Agent) handle(ctx context.Context, r *proto.PollReply) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.now != nil {
		for _, id := range r.Cancel {
			if id == a.now.id {
				a.now.cancel()
			}
		}
		return
	}
	switch {
	case r.Task != nil:
		// 活不随 ctx 结束：节点程序退出时由 stop 处理。
		work, cancel := context.WithCancel(context.WithoutCancel(ctx))
		a.now = &job{r.Task.ID, cancel}
		go a.work(ctx, work, r.Task)
	case r.Update != "":
		if err := a.replace(ctx, r.Update); err != nil {
			log.Printf("更新节点程序没成功：%v", err)
			sleep(ctx, 10*time.Second)
		}
	}
}

// stop 在节点程序退出时停掉手上的活。
func (a *Agent) stop() {
	a.mu.Lock()
	now := a.now
	a.mu.Unlock()
	if now != nil {
		now.cancel()
		select {
		case <-a.done:
		case <-time.After(5 * time.Second):
		}
	}
}

// work 做一件活，把结果报上去；报不上去就一直重试，活的编号先记在磁盘上。
func (a *Agent) work(ctx, work context.Context, t *proto.Task) {
	mark := a.path("tasks", fmt.Sprint(t.ID))
	writeFile(mark, nil, 0o600)
	res := a.do(ctx, work, t)
	a.report(ctx, t.ID, res)
	if ctx.Err() == nil {
		os.Remove(mark)
	}
	a.mu.Lock()
	a.now.cancel()
	a.now = nil
	a.mu.Unlock()
	a.done <- struct{}{}
}

func (a *Agent) report(ctx context.Context, id int64, res proto.Result) {
	for wait := time.Second; ctx.Err() == nil; wait = min(wait*2, 15*time.Second) {
		err := a.call(ctx, fmt.Sprintf("/agent/tasks/%d/done", id), res, nil)
		var no *refused
		if err == nil || errors.Is(err, ErrDeleted) || errors.As(err, &no) {
			return
		}
		sleep(ctx, wait)
	}
}

// reportInterrupted 把上次没做完就断掉的活报成失败，人可以重试。脚本还在跑的话先停掉，免得重试时两个一起跑。
func (a *Agent) reportInterrupted(ctx context.Context) {
	left, _ := os.ReadDir(a.path("tasks"))
	for _, f := range left {
		mark := a.path("tasks", f.Name())
		if id, err := strconv.ParseInt(f.Name(), 10, 64); err == nil {
			process, _ := os.ReadFile(mark)
			pid, _, _ := strings.Cut(string(process), " ")
			if n, _ := strconv.Atoi(pid); n > 0 && processID(n) == string(process) {
				syscall.Kill(-n, syscall.SIGKILL)
			}
			a.report(ctx, id, proto.Result{Lost: true, Error: "做到一半时节点程序或机器重启了，点“重试”接着做"})
		}
		if ctx.Err() == nil {
			os.Remove(mark)
		}
	}
}

// replace 换成平台上的程序，然后原地重启。
func (a *Agent) replace(ctx context.Context, sum string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	res, err := a.request(ctx, http.MethodGet, "/agent/bin/"+runtime.GOARCH, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	tmp := self + ".new"
	if err := download(tmp, res.Body, sum, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, self); err != nil {
		return err
	}
	log.Print("节点程序已更新，重新启动")
	return syscall.Exec(self, os.Args, os.Environ())
}

func selfSum() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	sum, _ := FileSum(self)
	return sum
}

// FileSum 算文件的 SHA-256。
func FileSum(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// download 写到 file，内容和 sum 对不上就删掉报错。
func download(file string, r io.Reader, sum string, mode os.FileMode) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), r)
	if err = errors.Join(err, f.Close()); err == nil && hex.EncodeToString(h.Sum(nil)) != sum {
		err = errors.New("下载的内容不完整")
	}
	if err != nil {
		os.Remove(file)
		return err
	}
	return os.Chmod(file, mode)
}

// writeFile 先写临时文件再改名，断电也不会留下半个文件。
func writeFile(file string, data []byte, mode os.FileMode) error {
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
