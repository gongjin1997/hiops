package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"hiops/internal/pack"
	"hiops/internal/proto"
)

const (
	smallFile  = 1 << 20 // 小文件复制，大文件用硬链接，免得占两份磁盘
	retryEvery = 2 * time.Second
	stopWait   = 5 * time.Second // 先请脚本自己退出，过这么久再强制结束
)

// do 做一件活，返回结果。做的过程边写日志边传。
func (a *Agent) do(ctx, work context.Context, t *proto.Task) proto.Result {
	l := newLog(ctx, a, t)
	timeout, cancel := context.WithTimeout(work, time.Duration(t.Timeout)*time.Second)
	defer cancel()
	var out map[string]string
	var err error
	switch t.Kind {
	case proto.Prepare:
		err = a.prepare(timeout, t, l)
	case proto.Run:
		out, err = a.script(timeout, t, l)
	case proto.HTTP:
		err = until(timeout, l, t.Wait, func() error { return checkHTTP(timeout, t) })
	case proto.TCP:
		err = until(timeout, l, t.Wait, func() error { return checkTCP(timeout, t.Target) })
	case proto.Clean:
		dir := a.path("installs", t.Install)
		if err = os.RemoveAll(dir); err == nil {
			l.line("已删除 " + dir)
		}
		a.prune()
	default:
		err = fmt.Errorf("节点程序不认识 %s，可能太旧了，稍等它自动更新", t.Kind)
	}
	switch {
	case err == nil:
	case work.Err() != nil:
		err = errors.New("已停止")
	case timeout.Err() != nil:
		err = fmt.Errorf("超过 %s还没做完，已停掉%s", duration(t.Timeout), after("：", err))
	}
	if err != nil {
		l.line("✗ " + err.Error())
	}
	l.close()
	res := proto.Result{Outputs: out}
	if err != nil {
		res.Error = l.mask(err.Error())
	}
	return res
}

func after(sep string, err error) string {
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "signal: ") {
		return ""
	}
	return sep + err.Error()
}

func duration(seconds int) string {
	if seconds%60 != 0 || seconds < 60 {
		return fmt.Sprintf("%d 秒", seconds)
	}
	return fmt.Sprintf("%d 分钟", seconds/60)
}

// workdir 是一个安装的工作目录，内容变了换新目录，正在用的旧脚本不受影响。
func (a *Agent) workdir(t *proto.Task) string {
	return a.path("installs", t.Install, t.Digest[:12])
}

// prepare 查端口和磁盘，再把安装包的文件下到工作目录。
func (a *Agent) prepare(ctx context.Context, t *proto.Task, l *taskLog) error {
	var busy []string
	for _, p := range t.Ports {
		if owner := portOwner(p.Port); owner != "" {
			busy = append(busy, fmt.Sprintf("%s %d 已经被%s占用", p.Title, p.Port, owner))
		}
	}
	if len(busy) > 0 {
		text := strings.Join(busy, "；")
		if t.PortsFatal {
			return errors.New(text + "。换个端口，或者先停掉占用的程序")
		}
		l.line("注意：" + text + "（可能就是之前装的）")
	}
	var need int64
	for _, f := range t.Files {
		if !a.has(f) {
			need += f.Size
		}
	}
	if free := diskFree(a.Dir); free < need+t.Disk {
		return fmt.Errorf("磁盘不够：%s 所在的分区还剩 %s，至少要 %s", a.Dir, human(free), human(need+t.Disk))
	}
	for i, f := range t.Files {
		if a.has(f) {
			continue
		}
		l.line(fmt.Sprintf("下载 %s（%s，第 %d/%d 个）", f.Path, human(f.Size), i+1, len(t.Files)))
		if err := a.fetch(ctx, f, l); err != nil {
			return fmt.Errorf("下载 %s 失败：%w", f.Path, err)
		}
	}
	dir := a.workdir(t)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	for _, f := range t.Files {
		if err := a.place(f, filepath.Join(dir, filepath.FromSlash(f.Path))); err != nil {
			return err
		}
	}
	if err := writeFile(filepath.Join(dir, ".ready"), nil, 0o600); err != nil {
		return err
	}
	os.RemoveAll(a.outputDir(t))
	a.keepRecent(filepath.Dir(dir), dir)
	a.prune()
	l.line(fmt.Sprintf("文件已放到 %s，共 %d 个", dir, len(t.Files)))
	return nil
}

// has 报告文件是不是已经在这台机器上。大小也要对：大文件和工作目录里的是同一份，脚本可能往里写过东西。
func (a *Agent) has(f proto.File) bool {
	info, err := os.Stat(a.path("files", f.Sum))
	return err == nil && info.Size() == f.Size
}

// fetch 下载一个文件，断了接着下。
func (a *Agent) fetch(ctx context.Context, f proto.File, l *taskLog) error {
	part := a.path("files", f.Sum+".part")
	report := time.Now().Add(10 * time.Second)
	var err error
	for try := 0; try < 5 && ctx.Err() == nil; try++ {
		if try > 0 {
			l.line(fmt.Sprintf("断了，接着下（%v）", err))
			sleep(ctx, retryEvery)
		}
		var size int64
		if size, err = a.fetchRest(ctx, f, part, func(got int64) {
			if time.Now().After(report) {
				l.line(fmt.Sprintf("已下载 %s / %s", human(got), human(f.Size)))
				report = time.Now().Add(10 * time.Second)
			}
		}); err != nil {
			var no *refused
			if errors.As(err, &no) || errors.Is(err, syscall.ENOSPC) {
				break
			}
			if size > 0 {
				try = 0 // 有进展就不算次数
			}
			continue
		}
		var sum string
		if sum, err = FileSum(part); err == nil && sum == f.Sum {
			return os.Rename(part, a.path("files", f.Sum))
		}
		os.Remove(part)
		err = errors.New("内容和平台上的对不上")
	}
	return errors.Join(err, ctx.Err())
}

// fetchRest 从上次断的地方往后下，返回这次下了多少。
func (a *Agent) fetchRest(ctx context.Context, f proto.File, part string, progress func(int64)) (int64, error) {
	out, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	at, err := out.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	if at >= f.Size {
		return 0, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.Config.Server+"/agent/files/"+f.Sum, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set(proto.Header, a.Config.ID+"."+a.Config.Secret)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-", at))
	res, err := a.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusPartialContent {
		return 0, &refused{res.StatusCode, "平台返回 " + res.Status}
	}
	buf := make([]byte, 256<<10)
	var got int64
	for {
		n, err := res.Body.Read(buf)
		if n > 0 {
			if _, err := out.Write(buf[:n]); err != nil {
				return got, err
			}
			got += int64(n)
			progress(at + got)
		}
		if err == io.EOF {
			return got, nil
		}
		if err != nil {
			return got, err
		}
	}
}

// place 把文件放进工作目录。小文件复制，脚本改了也不影响存着的那份。
func (a *Agent) place(f proto.File, to string) error {
	mode := fs.FileMode(0o600)
	if f.Exec {
		mode = 0o700
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	from := a.path("files", f.Sum)
	if f.Size > smallFile && os.Link(from, to) == nil {
		return os.Chmod(to, mode)
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// keepRecent 只留现在的和上一个版本的工作目录。
func (a *Agent) keepRecent(parent, current string) {
	entries, _ := os.ReadDir(parent)
	type dir struct {
		path string
		at   time.Time
	}
	var old []dir
	for _, e := range entries {
		p := filepath.Join(parent, e.Name())
		if info, err := e.Info(); err == nil && p != current {
			old = append(old, dir{p, info.ModTime()})
		}
	}
	slices.SortFunc(old, func(x, y dir) int { return y.at.Compare(x.at) })
	for _, d := range old[min(1, len(old)):] {
		os.RemoveAll(d.path)
	}
}

// prune 删掉没有工作目录在用的大文件，小文件都删（要用时很快能再下）。没下完的留一天，接着下时用得上。
func (a *Agent) prune() {
	entries, _ := os.ReadDir(a.path("files"))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		unused := false
		if strings.HasSuffix(e.Name(), ".part") {
			unused = time.Since(info.ModTime()) > 24*time.Hour
		} else if st, ok := info.Sys().(*syscall.Stat_t); ok {
			unused = st.Nlink == 1
		}
		if unused {
			os.Remove(a.path("files", e.Name()))
		}
	}
}

// script 执行一段命令。
func (a *Agent) script(ctx context.Context, t *proto.Task, l *taskLog) (map[string]string, error) {
	dir := a.workdir(t)
	if _, err := os.Stat(filepath.Join(dir, ".ready")); err != nil {
		l.line("工作目录不在，重新下发文件")
		p := *t
		p.Ports, p.Disk = nil, 0
		if err := a.prepare(ctx, &p, l); err != nil {
			return nil, err
		}
	}
	output := a.path("tasks", fmt.Sprintf("%d.out", t.ID))
	defer os.Remove(output)
	t.Env["HIOPS_OUTPUT"] = output
	t.Env["HIOPS_BIN"], _ = os.Executable()
	if err := render(dir, t); err != nil {
		return nil, err
	}
	var err error
	if t.Wait > 0 {
		// 检查类的命令没过就隔一会儿再试，输出有变化才写进日志。
		var last []byte
		err = until(ctx, l, t.Wait, func() error {
			var buf bytes.Buffer
			err := a.exec(ctx, dir, t, output, &buf)
			if !bytes.Equal(buf.Bytes(), last) {
				last = buf.Bytes()
				l.Write(last)
			}
			return err
		})
	} else {
		err = a.exec(ctx, dir, t, output, l)
	}
	if err != nil {
		return nil, err
	}
	return readOutput(output, l)
}

// render 把 *.tpl 里的 ${变量} 换成值，写成去掉 .tpl 的文件。不认识的 ${…} 原样留着。
func render(dir string, t *proto.Task) error {
	for _, f := range t.Files {
		name, ok := strings.CutSuffix(f.Path, ".tpl")
		if !ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
		if err != nil {
			return err
		}
		text, _ := pack.Expand(string(data), t.Env)
		mode := fs.FileMode(0o600)
		if f.Exec || strings.HasSuffix(name, ".sh") {
			mode = 0o700
		}
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(text), mode); err != nil {
			return err
		}
	}
	return nil
}

func (a *Agent) exec(ctx context.Context, dir string, t *proto.Task, output string, w io.Writer) error {
	if err := os.WriteFile(output, nil, 0o600); err != nil {
		return err
	}
	// 输出写到文件再读，不用管道：脚本里用 & 拉起的服务常常忘了改输出，
	// 用管道的话脚本一结束管道就关，服务下一次打日志就会死掉。
	out, err := os.CreateTemp(a.outputDir(t), "")
	if err != nil {
		return err
	}
	defer out.Close()
	shell, args := "bash", []string{"-eu", "-o", "pipefail", "-c", t.Script}
	if _, err := exec.LookPath("bash"); err != nil {
		shell, args = "sh", []string{"-eu", "-c", t.Script}
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	cmd := exec.CommandContext(ctx, shell, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.Env = dir, out, out, environ(t.Env)
	// 单独一个进程组：停止时连同子进程一起停；脚本正常结束时，它拉起的服务留着。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		killGroup(cmd.Process.Pid)
		return nil
	}
	cmd.WaitDelay = stopWait + time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	writeFile(a.path("tasks", fmt.Sprint(t.ID)), []byte(processID(cmd.Process.Pid)), 0o600)
	ended, copied := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(copied)
		if follow(out.Name(), w, ended) > maxOutput {
			stop(errors.New("输出太多，已停掉"))
		}
	}()
	err = cmd.Wait()
	close(ended)
	<-copied
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, ctx.Err()) {
		return cause
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return fmt.Errorf("命令失败，退出码 %d", exit.ExitCode())
	}
	return err
}

const maxOutput = 512 << 20 // 脚本疯了一样输出时停掉它，别把机器的磁盘写满

// outputDir 放脚本的原始输出，下次下发文件时清掉。
func (a *Agent) outputDir(t *proto.Task) string {
	dir := a.path("installs", t.Install, "output")
	os.MkdirAll(dir, 0o700)
	return dir
}

// follow 边写边读，ended 以后读到底为止，返回读了多少。
func follow(file string, w io.Writer, ended <-chan struct{}) int64 {
	f, err := os.Open(file)
	if err != nil {
		return 0
	}
	defer f.Close()
	var total int64
	buf := make([]byte, 64<<10)
	for last := false; ; {
		n, _ := f.Read(buf)
		if n > 0 {
			w.Write(buf[:n])
			if total += int64(n); total > maxOutput {
				return total
			}
			continue
		}
		if last {
			return total
		}
		select {
		case <-ended:
			last = true
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// killGroup 先请整组进程自己退出，过一会儿还在的强制结束。
func killGroup(pid int) {
	syscall.Kill(-pid, syscall.SIGTERM)
	time.AfterFunc(stopWait, func() { syscall.Kill(-pid, syscall.SIGKILL) })
}

// processID 记进程号和它的启动时刻，以后能认出是不是同一个进程。进程不在了返回空。
func processID(pid int) string {
	data, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	_, rest, ok := strings.Cut(string(data), ") ") // 名字里可能有空格，从括号后面数
	fields := strings.Fields(rest)
	if !ok || len(fields) < 20 {
		return ""
	}
	return fmt.Sprintf("%d %s", pid, fields[19])
}

// environ 是脚本能看到的环境变量：基本的几个，加上平台给的。节点程序自己的不往下传。
func environ(vars map[string]string) []string {
	path := os.Getenv("PATH")
	for _, dir := range []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		if !slices.Contains(filepath.SplitList(path), dir) {
			path = strings.TrimPrefix(path+":"+dir, ":")
		}
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		home = "/root"
	}
	env := []string{"PATH=" + path, "HOME=" + home, "LANG=C.UTF-8"}
	for k, v := range vars {
		env = append(env, k+"="+v)
	}
	return env
}

// readOutput 读脚本写到 $HIOPS_OUTPUT 的“名字=值”。
func readOutput(file string, l *taskLog) (map[string]string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		line := strings.TrimRight(s.Text(), "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.Trim(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" || name == "" {
			l.line("注意：$HIOPS_OUTPUT 里这一行不是“大写名字=值”，没有收：" + line)
			continue
		}
		out[name] = value
	}
	return out, s.Err()
}

// until 隔一会儿试一次，直到成功，或者试了 seconds 秒，返回最后一次的错误。间隔从短到长：起得快的服务很快就能看到好了。
func until(ctx context.Context, l *taskLog, seconds int, try func() error) error {
	last, end := "", time.Now().Add(time.Duration(seconds)*time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(end) {
		end = d
	}
	for wait := 100 * time.Millisecond; ; wait = min(wait*2, retryEvery) {
		err := try()
		if err == nil {
			l.line("✓ 正常")
			return nil
		}
		if ctx.Err() == nil && err.Error() != last {
			last = err.Error()
			l.line("还没好：" + last)
		}
		if ctx.Err() == nil && time.Until(end) > wait {
			sleep(ctx, wait)
			continue
		}
		if last != "" {
			return errors.New(last)
		}
		return err
	}
}

var checker = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	// 只是看服务活没活着，现场多是自签证书；也不走代理。
	Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true},
}

func checkHTTP(ctx context.Context, t *proto.Task) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.Target, nil)
	if err != nil {
		return err
	}
	res, err := checker.Do(req)
	if err != nil {
		return fmt.Errorf("访问 %s 不通：%w", t.Target, errors.Unwrap(err))
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		return fmt.Errorf("%s 返回 %s", t.Target, res.Status)
	}
	if t.Expect != "" {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		if !strings.Contains(string(body), t.Expect) {
			return fmt.Errorf("%s 返回的内容里没有“%s”", t.Target, t.Expect)
		}
	}
	return nil
}

func checkTCP(ctx context.Context, target string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		return fmt.Errorf("连不上 %s", target)
	}
	return conn.Close()
}
