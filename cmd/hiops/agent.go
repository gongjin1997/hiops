package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hiops/internal/agent"
)

// agentDir 是节点程序默认放的地方：root 放系统目录，普通用户放自己的目录。
func agentDir() string {
	if os.Geteuid() == 0 {
		return "/opt/hiops-agent"
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".hiops-agent")
}

func agentUnit(dir string) string {
	name := "hiops-agent"
	if base := filepath.Base(dir); base != name {
		name += "-" + base
	}
	return "/etc/systemd/system/" + name + ".service"
}

func agentJoin(args []string) error {
	f := flag.NewFlagSet("agent join", flag.ContinueOnError)
	url := f.String("server", "", "平台地址，例如 http://10.0.0.10:8080")
	token := f.String("token", "", "接入口令，写 - 从标准输入读")
	pin := f.String("pin", "", "平台证书的指纹，用自签证书时才要")
	name := f.String("name", "", "在平台上显示的名字，默认用主机名")
	ip := f.String("ip", "", "其他机器访问这台用的地址，默认自动取，多网卡时可能要自己写")
	dir := f.String("dir", agentDir(), "放节点程序和下发文件的目录")
	if err := parse(f, args); err != nil {
		return err
	}
	if *token == "-" {
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		*token = strings.TrimSpace(line)
	}
	if *url == "" || *token == "" {
		return errors.New("要写 --server 和 --token，在平台“主机资产”里复制接入命令最省事")
	}
	path, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	a, who, err := agent.Join(ctx, path, agent.Config{Server: *url, Pin: *pin}, *token, *name, *ip)
	if err != nil {
		return fmt.Errorf("没接上：%w", err)
	}
	bin := filepath.Join(path, "hiops")
	if err := copySelf(bin); err != nil {
		return err
	}
	unit, note := agentUnit(path), ""
	if needSystemd() == nil {
		command := bin + " agent run --dir " + path
		// 安装脚本拉起的服务都在节点程序这个单元里：重启节点程序不能带走它们，也不给它们加限制。
		if err := writeUnit(unit, "Hand Infra OPS agent", command, "KillMode=process\nTasksMax=infinity\nOOMPolicy=continue\n"); err != nil {
			return err
		}
		err = systemctl("restart", unit)
	} else {
		note = "\n注意：节点程序只在后台运行，机器重启后要重新接入（要 root 和 systemd 才能开机自启）"
		if os.Geteuid() != 0 {
			note += "\n注意：现在不是 root，需要 root 的安装脚本会失败，建议前面加 sudo 重新执行"
		}
		err = background(path, bin)
	}
	if err != nil {
		return err
	}
	if err := a.WaitOnline(20 * time.Second); err != nil {
		return err
	}
	fmt.Printf("✓ 已接入 %s%s\n", who, note)
	return nil
}

// background 没有 systemd 时放到后台运行，进程号记在 pid 里。
func background(dir, bin string) error {
	stopBackground(dir)
	out, err := os.OpenFile(filepath.Join(dir, "agent.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	cmd := exec.Command(bin, "agent", "run", "--dir", dir)
	cmd.Stdout, cmd.Stderr, cmd.Dir = out, out, dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
}

func stopBackground(dir string) {
	data, err := os.ReadFile(filepath.Join(dir, "pid"))
	pid, bad := strconv.Atoi(string(data))
	if err != nil || bad != nil {
		return
	}
	// 进程号可能早就给了别的程序，认准是这个目录里的节点程序才停。
	line, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if !strings.Contains(string(line), "\x00agent\x00run\x00--dir\x00"+dir+"\x00") {
		return
	}
	syscall.Kill(pid, syscall.SIGTERM)
	for range 100 {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	syscall.Kill(pid, syscall.SIGKILL)
}

func agentRun(args []string) error {
	f := flag.NewFlagSet("agent run", flag.ContinueOnError)
	dir := f.String("dir", agentDir(), "节点程序的目录")
	if err := parse(f, args); err != nil {
		return err
	}
	a, err := agent.Load(*dir)
	if err != nil {
		return err
	}
	a.Update = true
	syscall.Umask(0o022) // 安装脚本建的文件按平常的权限，别的用户起的服务也读得到
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch err := a.Run(ctx); {
	case errors.Is(err, agent.ErrDeleted):
		left, err := removeFiles(a.Dir)
		log.Printf("平台上已经删掉这台机器，节点程序也卸掉了%s", left)
		return errors.Join(err, leaveUnit(agentUnit(a.Dir)))
	case !errors.Is(err, context.Canceled):
		return err
	}
	return nil
}

// removeFiles 删掉节点程序的身份、程序和下发的文件。没在平台上卸载的安装，工作目录留着：里面的文件可能正用着。
func removeFiles(dir string) (note string, err error) {
	installs := filepath.Join(dir, "installs")
	left, _ := os.ReadDir(installs)
	if len(left) == 0 {
		return "", os.RemoveAll(dir)
	}
	all, err := os.ReadDir(dir)
	for _, f := range all {
		if f.Name() != "installs" {
			err = errors.Join(err, os.RemoveAll(filepath.Join(dir, f.Name())))
		}
	}
	return fmt.Sprintf("。有 %d 个安装没在平台上卸载，它们的文件留在 %s", len(left), installs), err
}

func agentRemove(args []string) error {
	f := flag.NewFlagSet("agent remove", flag.ContinueOnError)
	dir := f.String("dir", agentDir(), "节点程序的目录")
	if err := parse(f, args); err != nil {
		return err
	}
	path, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(path, "agent.json")); err != nil {
		return fmt.Errorf("%s 里没有节点程序", path)
	}
	if err := removeUnit(agentUnit(path)); err != nil {
		return err
	}
	stopBackground(path)
	left, err := removeFiles(path)
	if err != nil {
		return err
	}
	fmt.Printf("节点程序已卸掉%s。平台上的主机记录在“主机资产”里删。\n", left)
	return nil
}
