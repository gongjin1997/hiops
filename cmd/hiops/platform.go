package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"hiops/internal/core"
	"hiops/internal/server"
)

const (
	platformDir  = "/opt/hiops"
	platformUnit = "/etc/systemd/system/hiops.service"
)

// platformFlags 是平台的全部设置，就这几个。
type platformFlags struct {
	*flag.FlagSet
	data, listen, cert, key *string
}

func newPlatformFlags(name, data string) platformFlags {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	return platformFlags{f,
		f.String("data", data, "数据目录，平台的东西全在里面"),
		f.String("listen", ":8080", "监听的地址"),
		f.String("tls-cert", "", "HTTPS 证书文件，不给就用 HTTP"),
		f.String("tls-key", "", "HTTPS 私钥文件"),
	}
}

// use 换成系统服务文件里写的设置，没装过时不动。
func (f platformFlags) use(unit string) platformFlags {
	for line := range strings.SplitSeq(unit, "\n") {
		if rest, ok := strings.CutPrefix(line, "ExecStart="); ok {
			f.Parse(strings.Fields(rest)[2:])
		}
	}
	return f
}

// installed 是装成系统服务时用的设置，没装过就是默认的。
func installed(name string) platformFlags {
	unit, _ := os.ReadFile(platformUnit)
	return newPlatformFlags(name, filepath.Join(platformDir, "data")).use(string(unit))
}

func serve(args []string) error {
	f := newPlatformFlags("serve", "")
	if err := parse(f.FlagSet, args); err != nil {
		return err
	}
	if *f.data == "" {
		return errors.New("用 --data 指定数据目录，例如 --data ./data")
	}
	o := server.Options{Version: versionText(), Secure: *f.cert != ""}
	if o.Secure {
		pair, err := tls.LoadX509KeyPair(*f.cert, *f.key)
		if err != nil {
			return fmt.Errorf("证书或私钥读不了：%w", err)
		}
		sum := sha256.Sum256(pair.Leaf.RawSubjectPublicKeyInfo)
		o.Pin = hex.EncodeToString(sum[:])
	}
	var err error
	if _, o.Port, err = net.SplitHostPort(*f.listen); err != nil {
		return fmt.Errorf("--listen 写成 :8080 或 10.0.0.1:8080，现在是 %q", *f.listen)
	}
	if o.Self, err = os.Executable(); err != nil {
		return err
	}
	o.BinDirs = []string{filepath.Dir(o.Self), filepath.Join(*f.data, "bin")}
	c, err := core.Open(*f.data)
	if err != nil {
		return err
	}
	defer c.Close()
	s, err := server.New(c, o)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("平台 %s 已启动，监听 %s，数据目录 %s", o.Version, *f.listen, c.Dir)
	if _, err := os.Stat(c.InitialPasswordFile()); err == nil {
		log.Printf("第一次登录用 admin，密码在 %s 里", c.InitialPasswordFile())
	}
	return s.Serve(ctx, *f.listen, *f.cert, *f.key)
}

// install 把自己装成系统服务。已经装过的沿用原来的设置，只换程序。
func install(args []string) error {
	f := installed("install")
	_, oldPort, _ := net.SplitHostPort(*f.listen)
	if err := parse(f.FlagSet, args); err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(*f.listen)
	if err != nil {
		return fmt.Errorf("--listen 写成 :8080 或 10.0.0.1:8080，现在是 %q", *f.listen)
	}
	if err := needSystemd(); err != nil {
		return fmt.Errorf("%w。也可以直接运行：hiops serve --data 目录", err)
	}
	for _, path := range []*string{f.data, f.cert, f.key} { // 系统服务不在现在这个目录里启动
		if *path == "" {
			continue
		}
		if *path, _ = filepath.Abs(*path); strings.ContainsAny(*path, " \t%\"'") {
			return fmt.Errorf("路径里不能有空格、引号和 %%：%s", *path)
		}
	}
	// 平台没在运行，或者要换端口，端口就该空着。
	if port != oldPort || exec.Command("systemctl", "is-active", "--quiet", filepath.Base(platformUnit)).Run() != nil {
		l, err := net.Listen("tcp", *f.listen)
		if errors.Is(err, syscall.EADDRINUSE) {
			return fmt.Errorf("%s 已经被别的程序占用，换一个端口：hiops install --listen :9090", *f.listen)
		} else if err != nil {
			return fmt.Errorf("--listen 不能写成 %s：%w", *f.listen, err)
		}
		l.Close()
	}
	if err := os.MkdirAll(platformDir, 0o755); err != nil {
		return err
	}
	bin := filepath.Join(platformDir, "hiops")
	if err := copySelf(bin); err != nil {
		return err
	}
	// 其他架构机器用的节点程序，放在旁边的一起带过去。
	self, _ := os.Executable()
	others, _ := filepath.Glob(filepath.Join(filepath.Dir(self), "hiops-linux-*"))
	for _, file := range others {
		if err := copyFile(file, filepath.Join(platformDir, filepath.Base(file))); err != nil {
			return err
		}
	}
	line := []string{bin, "serve"}
	f.VisitAll(func(fl *flag.Flag) {
		if v := fl.Value.String(); v != "" {
			line = append(line, "--"+fl.Name, v)
		}
	})
	if err := writeUnit(platformUnit, "Hand Infra OPS", strings.Join(line, " "), ""); err != nil {
		return err
	}
	if err := systemctl("restart", platformUnit); err != nil {
		return err
	}
	scheme := "http"
	if *f.cert != "" {
		scheme = "https"
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if err := waitHealthy(scheme + "://" + net.JoinHostPort(host, port) + "/healthz"); err != nil {
		return fmt.Errorf("服务没起来，看日志：journalctl -u hiops -n 50\n%w", err)
	}
	fmt.Printf("✓ 平台 %s 已启动\n\n浏览器打开：\n", versionText())
	for _, ip := range localIPs() {
		fmt.Printf("  %s://%s\n", scheme, net.JoinHostPort(ip, port))
	}
	file := filepath.Join(*f.data, "initial-password.txt")
	if password, err := os.ReadFile(file); err == nil {
		fmt.Printf("\n用户名 admin，初始密码 %s（登录后要改掉）\n", strings.TrimSpace(string(password)))
	}
	if allow := firewall(port); allow != "" {
		fmt.Printf("\n这台机器开着防火墙。打不开页面、机器接不进来的话，放行端口：\n  %s\n", allow)
	}
	return nil
}

// firewall 在防火墙开着时给出放行端口的命令。只提醒，不替人改。
func firewall(port string) string {
	if exec.Command("systemctl", "is-active", "--quiet", "firewalld").Run() == nil {
		return "firewall-cmd --permanent --add-port=" + port + "/tcp && firewall-cmd --reload"
	}
	if out, _ := exec.Command("ufw", "status").Output(); strings.Contains(string(out), "Status: active") {
		return "ufw allow " + port + "/tcp"
	}
	return ""
}

func remove(args []string) error {
	if err := parse(flag.NewFlagSet("remove", flag.ContinueOnError), args); err != nil {
		return err
	}
	if _, err := os.Stat(platformUnit); err != nil {
		return errors.New("这台机器上没有装成系统服务的平台")
	}
	data := *installed("remove").data
	if err := removeUnit(platformUnit); err != nil {
		return err
	}
	fmt.Printf("平台已停止，不再开机启动。程序还在 %s，数据还在 %s，确定不要了再手工删。\n", platformDir, data)
	return nil
}

func resetPassword(args []string) error {
	f := installed("reset-password")
	var user string
	if err := parse(f.FlagSet, args, &user); err != nil {
		return err
	}
	if user == "" {
		return errors.New("写上用户名，例如 hiops reset-password admin")
	}
	// 平台在运行时数据目录是占着的，直接改数据库里那一行就行，不用停。
	password, err := core.ResetOffline(*f.data, user)
	if err != nil {
		return err
	}
	fmt.Printf("%s 的新密码：%s（登录后要改掉）\n", user, password)
	return nil
}

func waitHealthy(url string) error {
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	var err error
	for range 30 {
		var res *http.Response
		if res, err = client.Get(url); err == nil {
			body, _ := io.ReadAll(io.LimitReader(res.Body, 100))
			res.Body.Close()
			if strings.HasPrefix(string(body), "hiops ") {
				return nil
			}
			err = fmt.Errorf("%s 上是别的程序", url)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return err
}

func localIPs() []string {
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			out = append(out, n.IP.String())
		}
	}
	return out
}

// 下面几个平台和节点程序都用。

func hasSystemd() bool {
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

func needSystemd() error {
	if os.Geteuid() != 0 {
		return errors.New("要用 root 执行，前面加 sudo")
	}
	if !hasSystemd() {
		return errors.New("这台机器没有 systemd，装不成系统服务")
	}
	return nil
}

func writeUnit(file, title, command, extra string) error {
	return os.WriteFile(file, []byte(`[Unit]
Description=`+title+`
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=`+command+`
Restart=always
RestartSec=3
LimitNOFILE=1048576
`+extra+`
[Install]
WantedBy=multi-user.target
`), 0o644)
}

func systemctl(action, unit string) error {
	name := filepath.Base(unit)
	for _, args := range [][]string{{"daemon-reload"}, {"enable", "--quiet", name}, {action, name}} {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s 失败：%s", strings.Join(args, " "), strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func removeUnit(unit string) error {
	if _, err := os.Stat(unit); err != nil {
		return nil
	}
	if err := needSystemd(); err != nil {
		return err
	}
	name := filepath.Base(unit)
	if out, err := exec.Command("systemctl", "disable", "--now", name).CombinedOutput(); err != nil {
		return fmt.Errorf("停不掉 %s：%s", name, strings.TrimSpace(string(out)))
	}
	if err := os.Remove(unit); err != nil {
		return err
	}
	return exec.Command("systemctl", "daemon-reload").Run()
}

// leaveUnit 给正在这个服务里运行的程序卸掉自己用。
func leaveUnit(unit string) error {
	if _, err := os.Stat(unit); err != nil {
		return nil
	}
	name := filepath.Base(unit)
	if out, err := exec.Command("systemctl", "disable", name).CombinedOutput(); err != nil {
		return fmt.Errorf("停用 %s 失败：%s", name, strings.TrimSpace(string(out)))
	}
	if err := os.Remove(unit); err != nil {
		return err
	}
	// 这里不能 daemon-reload：设置一丢，systemd 会在退出时把脚本拉起的服务一起杀掉。不等结果：它要等这个程序退出。
	return exec.Command("systemctl", "stop", "--no-block", name).Run()
}

func copySelf(to string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return copyFile(self, to)
}

// copyFile 在目标目录里写好再改名，正在运行的程序也能换。
func copyFile(from, to string) error {
	if a, err := os.Stat(from); err == nil {
		if b, err := os.Stat(to); err == nil && os.SameFile(a, b) {
			return nil
		}
	}
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.WriteFile(to+".new", data, 0o755); err != nil {
		return err
	}
	return os.Rename(to+".new", to)
}
