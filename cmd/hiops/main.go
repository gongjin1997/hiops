package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	"hiops/internal/app"
	"hiops/internal/conf"
	"hiops/internal/httpx"
	"hiops/internal/software"
	"hiops/internal/web"
)

func main() {
	// 启动前尽早启用日志脱敏；待 P4-15 将日志脱敏词迁入数据库系统设置后移除此处的启动前环境变量回退。
	log.SetOutput(httpx.NewSensitiveLogWriter(os.Stderr, httpx.ParseSensitiveLogWords(os.Getenv("HIOPS_SECURITY_SENSITIVE_WORDS"))))
	if err := run(os.Args[1:], os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func run(args []string, stdout io.Writer) error {
	mode := "serve"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		mode = args[0]
		rest = args[1:]
	}
	if mode == "admin" {
		return runAdmin(rest, stdout)
	}
	if mode != "serve" && mode != "api" && mode != "worker" && mode != "migrate" {
		return errors.New("用法: hiops [serve|api|worker|migrate|admin] [--config <配置文件>]")
	}

	fs := flag.NewFlagSet("hiops "+mode, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var configPath string
	fs.StringVar(&configPath, "config", "", "hiops.yaml 配置文件路径")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("用法: hiops [serve|api|worker|migrate|admin] [--config <配置文件>]")
	}

	cfg, sec, err := conf.LoadDefault(configPath)
	if err != nil {
		return err
	}
	log.SetOutput(httpx.NewSensitiveLogWriter(os.Stderr, httpx.ParseSensitiveLogWords(cfg.Security.SensitiveWords)))
	software.SetStagingDirectory(cfg.Software.StageDir)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.Software.StageDir != "" && os.Getenv("TMPDIR") == "" {
		// Multipart forms and workbook decoders use os.TempDir internally.
		// Keep their working files on this instance's disk, under a process
		// lock so a restart can reclaim the abandoned directory.
		dir, release, err := software.NewDownloadStage()
		if err != nil {
			return err
		}
		defer release()
		if err := os.Setenv("TMPDIR", dir); err != nil {
			return err
		}
		defer os.Unsetenv("TMPDIR")
	}

	if mode == "migrate" {
		if sec.DatabaseURL == "" {
			return errors.New("请配置 database.url_file / HIOPS_DATABASE_URL_FILE（或不含密码的 database.url / HIOPS_DATABASE_URL）")
		}
	} else {
		if err := conf.ValidateRequiredForRun(cfg, sec); err != nil {
			return err
		}
	}
	options, err := configuredPlatform(cfg, sec)
	if err != nil {
		return err
	}

	db, err := sql.Open("postgres", sec.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(cfg.Database.MaxOpenConns)
	db.SetMaxIdleConns(cfg.Database.MaxIdleConns)
	db.SetConnMaxLifetime(30 * time.Minute)

	log.Print(cfg.Summary(sec))

	startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	options.StrictCSRF = true
	srv, err := app.New(startCtx, db, options)
	if err != nil {
		return err
	}
	defer srv.Close()

	if mode == "migrate" {
		_, _ = fmt.Fprintln(stdout, "数据库迁移已完成")
		return nil
	}
	if mode == "worker" {
		stopWorkers := startServiceWorkers(ctx, mode, srv)
		defer stopWorkers()
		<-ctx.Done()
		return nil
	}

	addr := cfg.Server.Listen
	server := &http.Server{Addr: addr, Handler: srv.Handler(web.Handler()), ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 2 * time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = srv.RecordRunningInstallation(startCtx); err != nil {
		return fmt.Errorf("登记发行信息: %w", err)
	}
	listeners := []net.Listener{listener}
	if ip := strings.TrimSpace(cfg.Server.LANIP); ip != "" {
		_, port, err := net.SplitHostPort(listener.Addr().String())
		if err != nil {
			return err
		}
		lan, err := listenLAN(ip, port)
		if err != nil {
			log.Printf("局域网监听未启动：%v；主入口仍监听 %s", err, listener.Addr())
		} else {
			defer lan.Close()
			listeners = append(listeners, lan)
		}
	}
	// Claim work only after the API can bind and record the running installation.
	stopWorkers := startServiceWorkers(ctx, mode, srv)
	defer stopWorkers()
	stopped := make(chan error, len(listeners))
	for _, l := range listeners {
		log.Printf("hiops %s listening on %s", strings.ToUpper(mode), l.Addr())
		go func() { stopped <- server.Serve(l) }()
	}
	select {
	case <-ctx.Done():
	case err = <-stopped:
		if !errors.Is(err, http.ErrServerClosed) {
			server.Close()
			return fmt.Errorf("http: %w", err)
		}
	}
	shut, cancelShutdown := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancelShutdown()
	if err := server.Shutdown(shut); err != nil {
		_ = server.Close()
		return err
	}
	return nil
}

func runAdmin(args []string, stdout io.Writer) error {
	if len(args) >= 2 && args[0] == "config" && args[1] == "check" {
		fs := flag.NewFlagSet("hiops admin config check", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var configPath string
		fs.StringVar(&configPath, "config", "", "hiops.yaml 配置文件路径")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("用法: hiops admin config check [--config <配置文件>]")
		}
		cfg, sec, err := conf.LoadDefault(configPath)
		if err != nil {
			return err
		}
		if err := conf.ValidateRequiredForRun(cfg, sec); err != nil {
			return err
		}
		if _, err := configuredPlatform(cfg, sec); err != nil {
			return err
		}
		_, err = io.WriteString(stdout, cfg.Summary(sec))
		return err
	}
	return errors.New("用法: hiops admin config check [--config <配置文件>]")
}

// Stop every loop before releasing its database and temporary files.
func startServiceWorkers(parent context.Context, mode string, srv *app.Server) func() {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	workers.Go(func() { software.RunDownloadStageReaper(ctx) })
	if mode != "api" {
		workers.Go(func() { srv.RunSchedulers(ctx) })
	}
	return func() { cancel(); workers.Wait() }
}
