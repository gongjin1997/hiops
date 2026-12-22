// hiops-upgrader supervises one local, loopback Hand Infra OPS installation.
package main

import (
	"context"
	"database/sql"
	"errors"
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

	_ "github.com/lib/pq"

	"hiops/internal/conf"
	"hiops/internal/httpx"
	"hiops/internal/upgrade"
)

type supervisor struct {
	state  string
	ready  string
	source upgrade.Source
	db     *sql.DB
	server *exec.Cmd
	done   chan struct{}
}

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		version, builtAt := httpx.RuntimeBuildInfo()
		if builtAt == "" {
			builtAt = "未记录"
		}
		fmt.Printf("Hand Infra OPS 平台升级器（hiops-upgrader）\n程序版本: %s\n构建时间: %s\n", version, builtAt)
		return
	}
	if len(os.Args) > 1 {
		log.Fatal("用法: hiops-upgrader [version|--version]")
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	cfg, sec, err := conf.LoadDefault("")
	if err != nil {
		return err
	}
	state, address := cfg.Upgrade.StateDir, cfg.Server.Listen
	connection := sec.DatabaseURL
	source := upgrade.Source{Directory: cfg.Upgrade.Dir, TrustedDigest: cfg.Upgrade.Digest}
	host, port, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() || port == "" || port == "0" {
		return errors.New("升级执行器要求 HIOPS_SERVER_LISTEN 明确绑定到本机回环地址和非零端口")
	}
	if state == "" || !filepath.IsAbs(state) || connection == "" || source.Directory == "" {
		return errors.New("须配置绝对本地状态目录、业务数据库和可信升级目录")
	}
	if err = source.Validate(); err != nil {
		return err
	}
	d, err := os.Open(state)
	if err != nil {
		return err
	}
	defer d.Close()
	fi, err := d.Stat()
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0077 != 0 {
		return errors.New("升级状态目录必须仅对运行账号可访问")
	}
	if err = syscall.Flock(int(d.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("此目录已有运行中的升级执行器")
	}
	defer syscall.Flock(int(d.Fd()), syscall.LOCK_UN)
	db, err := sql.Open("postgres", connection)
	if err != nil {
		return errors.New("业务库连接配置无效")
	}
	defer db.Close()
	db.SetMaxOpenConns(3)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	s := supervisor{state: state, ready: "http://" + address + "/readyz", source: source, db: db}
	if err = s.start(ctx); err != nil {
		return err
	}
	defer s.stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.done:
			return errors.New("被监管的 Go 进程已退出")
		case <-ticker.C:
			_, err = upgrade.RunQueuedPlatformUpgrade(ctx, db, s.install)
			if err != nil {
				log.Printf("本地升级执行结果：%v", err)
			}
		}
	}
}

func (s *supervisor) start(ctx context.Context) error {
	path := filepath.Join(s.state, "hiops")
	stat, err := os.Lstat(path)
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0100 == 0 {
		return errors.New("状态目录缺少可执行的 Go 入口文件")
	}
	cmd := exec.Command(path)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err = cmd.Start(); err != nil {
		return err
	}
	s.server = cmd
	wait := make(chan struct{})
	s.done = wait
	go func() {
		_ = cmd.Wait()
		close(wait)
	}()
	if err = s.waitReady(ctx); err != nil {
		s.stop()
	}
	return err
}

// readyWait is how long a running Go process may take to become ready. The
// process migrates the schema before /readyz answers, so the wait follows the
// server's own startup deadline; an exit is detected separately and at once.
const readyWait = 30 * time.Minute

func (s *supervisor) waitReady(ctx context.Context) error {
	probe, cancel := context.WithTimeout(ctx, readyWait)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		select {
		case <-s.done:
			return errors.New("Go 进程在就绪前退出")
		case <-probe.Done():
			return errors.New("Go 进程未在等待期内就绪")
		case <-ticker.C:
			request, err := http.NewRequestWithContext(probe, http.MethodGet, s.ready, nil)
			if err != nil {
				return err
			}
			response, err := client.Do(request)
			if err != nil {
				continue
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
		}
	}
}

func (s *supervisor) stop() {
	if s.server == nil {
		return
	}
	cmd := s.server
	s.server = nil
	_ = cmd.Process.Signal(syscall.SIGTERM)
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-s.done:
	case <-timer.C:
		_ = cmd.Process.Kill()
		<-s.done
	}
}

func (s *supervisor) schema(ctx context.Context) (int, error) {
	var version int
	err := s.db.QueryRowContext(ctx, "SELECT max(version) FROM store_schema_versions").Scan(&version)
	return version, err
}

func (s *supervisor) install(ctx context.Context, expected upgrade.Release) error {
	found, err := s.source.Candidate()
	if err != nil || found != expected {
		return errors.New("人工确认的发行与本地可信包不匹配")
	}
	from, err := s.schema(ctx)
	if err != nil {
		return err
	}
	if expected.SchemaVersion < from {
		return errors.New("发行包的数据库版本已落后")
	}
	tmp, err := os.CreateTemp(s.state, ".candidate-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = s.source.StageBinary(expected, tmp)
	if err == nil {
		err = tmp.Chmod(0700)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}

	current := filepath.Join(s.state, "hiops")
	backup := filepath.Join(s.state, "hiops.previous")
	nextBackup := filepath.Join(s.state, ".previous-next")
	if err = os.Remove(nextBackup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = os.Link(current, nextBackup); err != nil {
		return err
	}
	defer os.Remove(nextBackup)
	if err = os.Rename(nextBackup, backup); err != nil {
		return err
	}
	s.stop()
	if err = os.Rename(tmp.Name(), current); err == nil {
		err = s.start(ctx)
	}
	if err == nil {
		var actual string
		var schemaVersion int
		err = s.db.QueryRowContext(ctx, "SELECT digest,schema_version FROM upgrade_platform_installs ORDER BY seq DESC LIMIT 1").Scan(&actual, &schemaVersion)
		if err == nil && (actual != expected.BinaryDigest || schemaVersion != expected.SchemaVersion) {
			err = errors.New("启动回执的二进制或数据库版本与人工确认不一致")
		}
	}
	if err == nil {
		return nil
	}
	s.stop()
	detail := strings.TrimSpace(err.Error())
	recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer cancel()
	now, schemaErr := s.schema(recoverCtx)
	if schemaErr != nil || now != from {
		return fmt.Errorf("新进程未就绪且数据库状态需核对，保留上一发行文件：%s", detail)
	}
	if restoreErr := os.Rename(backup, current); restoreErr != nil {
		return fmt.Errorf("新进程未就绪且旧可执行文件无法恢复：%w", restoreErr)
	}
	if restoreErr := s.start(recoverCtx); restoreErr != nil {
		return fmt.Errorf("新进程未就绪且旧进程恢复失败：%w", restoreErr)
	}
	return fmt.Errorf("%w：%s", upgrade.ErrPreviousRestored, detail)
}
