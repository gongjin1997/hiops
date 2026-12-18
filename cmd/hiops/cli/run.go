package cli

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
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/migrate/previous"
	"hiops/internal/software"
	"hiops/internal/web"
)

func isHelpArg(arg string) bool {
	return arg == "-h" || arg == "--help" || arg == "help"
}

func writeRootHelp(w io.Writer) error {
	_, err := io.WriteString(w, `Hand Infra OPS（汉得基础架构运维平台）命令行工具

用法:
  hiops <子命令> [参数]

子命令:
  serve     启动一体化服务（HTTP 接口 + 新控制台 + 后台调度器，默认）
  api       仅启动 HTTP 接口与控制台（不运行后台调度器）
  worker    仅启动后台调度与任务执行进程
  migrate   执行数据库架构迁移或从旧版升级迁移
  admin     平台管理命令（配置检查、初始化管理员、重置口令、密钥轮换、数据校验）
  version   显示产品版本、构建时间与数据库结构版本
  help      显示本帮助信息

首次安装常用示例:
  1. 数据库迁移:   hiops migrate --config /etc/hiops/hiops.yaml
  2. 初始化管理员: hiops admin init --config /etc/hiops/hiops.yaml --password-file /etc/hiops/initial-admin.pass
  3. 启动服务:     hiops serve --config /etc/hiops/hiops.yaml

查看子命令参数说明:
  hiops <子命令> --help
  hiops admin <子命令> --help
`)
	return err
}

func writeSubcommandHelp(w io.Writer, usage, desc string, fs *flag.FlagSet, examples string) error {
	if _, err := fmt.Fprintf(w, "%s\n\n用法:\n  %s\n", desc, usage); err != nil {
		return err
	}
	hasFlags := false
	fs.VisitAll(func(*flag.Flag) { hasFlags = true })
	if hasFlags {
		if _, err := io.WriteString(w, "\n参数:\n"); err != nil {
			return err
		}
		fs.VisitAll(func(f *flag.Flag) {
			def := ""
			if f.DefValue != "" && f.DefValue != "false" {
				def = fmt.Sprintf("（默认 %s）", f.DefValue)
			}
			_, _ = fmt.Fprintf(w, "  --%-24s %s%s\n", f.Name, f.Usage, def)
		})
	}
	if strings.TrimSpace(examples) != "" {
		_, _ = fmt.Fprintf(w, "\n示例:\n%s\n", examples)
	}
	return nil
}

func writeVersionInfo(w io.Writer) error {
	ver, builtAt := httpx.RuntimeBuildInfo()
	if builtAt == "" {
		builtAt = "未记录"
	}
	migs := app.SchemaMigrations()
	schemaHead := 0
	if len(migs) > 0 {
		schemaHead = migs[len(migs)-1].Version
	}
	_, err := fmt.Fprintf(w, "Hand Infra OPS\n产品版本: %s\n构建时间: %s\n数据库结构版本: v%d\n", ver, builtAt, schemaHead)
	return err
}

// StartupTimeout bounds schema migration and server initialisation at start.
var StartupTimeout = 30 * time.Minute

func Run(args []string, stdout io.Writer) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		return writeRootHelp(stdout)
	}
	if len(args) > 0 && (args[0] == "version" || args[0] == "--version") {
		return writeVersionInfo(stdout)
	}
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
		return errors.New("用法: hiops [serve|api|worker|migrate|admin|version|help] [--config <配置文件>]")
	}

	fs := flag.NewFlagSet("hiops "+mode, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var configPath string
	var upgradeFromPrevious bool
	var backupDir, previousEnvFile, previousYAMLFile, installedEnv, installedAppID, targetDBURLFile, runID string
	fs.StringVar(&configPath, "config", "", "hiops.yaml 配置文件路径")
	if mode == "migrate" {
		fs.BoolVar(&upgradeFromPrevious, "upgrade-from-previous", false, "从上一代版本执行一次性升级迁移（方案 10.1）")
		fs.StringVar(&backupDir, "backup-dir", "", "升级导出与报告输出目录（--upgrade-from-previous 必填）")
		fs.StringVar(&previousEnvFile, "previous-env-file", "", "旧版本环境变量文件路径（导入连接配置与运行设置）")
		fs.StringVar(&previousYAMLFile, "previous-config", "", "旧版本配置文件路径（可选，用于导入 transition 项）")
		fs.StringVar(&installedEnv, "installed-env", "", "旧安装环境标识（未设置时默认为 main）")
		fs.StringVar(&installedAppID, "installed-app-id", "", "旧安装应用标识（未设置时默认为 hiops）")
		fs.StringVar(&targetDBURLFile, "target-db-url-file", "", "目标业务数据库连接串文件（每行一个 DSN，改名旧 sql_version 表）")
		fs.StringVar(&runID, "run-id", "", "指定升级任务编号（用于断点续跑）")
	}
	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			descMap := map[string]string{
				"serve":   "启动一体化服务（HTTP 接口、新控制台与后台调度器）",
				"api":     "仅启动 HTTP 接口与控制台进程",
				"worker":  "仅启动后台调度与异步任务执行进程",
				"migrate": "执行平台数据库结构迁移或旧版本升级迁移",
			}
			return writeSubcommandHelp(stdout, "hiops "+mode+" [参数]", descMap[mode], fs, "")
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("用法: hiops [serve|api|worker|migrate|admin] [--config <配置文件>]")
	}

	var (
		cfg conf.Config
		sec conf.Secrets
		err error
	)
	if mode == "migrate" {
		cfg, sec, err = conf.LoadForInit(configPath)
	} else {
		cfg, sec, err = conf.LoadDefault(configPath)
	}
	if err != nil {
		return err
	}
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

	// Startup applies schema migrations and backfills before serving, so its
	// deadline has to fit a large database rather than a quick connect.
	startCtx, cancel := context.WithTimeout(ctx, StartupTimeout)
	defer cancel()
	if mode == "migrate" {
		if upgradeFromPrevious {
			migCtx, migCancel := context.WithTimeout(ctx, 30*time.Minute)
			defer migCancel()
			rep, err := previous.Run(migCtx, db, previous.Options{
				BackupDir:        backupDir,
				PreviousEnvFile:  previousEnvFile,
				PreviousYAMLFile: previousYAMLFile,
				InstalledEnv:     firstString(installedEnv, options.LegacyProject),
				InstalledAppID:   firstString(installedAppID, options.LegacyAppID),
				CredentialKey:    sec.CredentialKey,
				TargetDBURLFile:  targetDBURLFile,
				RunID:            runID,
			})
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(stdout, "升级迁移已完成（任务 %s，v125 审计分区耗时 %d ms，升级遗留 %d 条）\n报告 JSON：%s\n报告 HTML：%s\n",
				rep.RunID, rep.V125AuditPartitionMs, len(rep.Leftovers), rep.JSONReportPath, rep.HTMLReportPath)
			return nil
		}
		if err := app.MigrateSchema(startCtx, db, options.LegacyProject); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(stdout, "数据库迁移已完成")
		return nil
	}
	options.StrictCSRF = true
	srv, err := app.New(startCtx, db, options)
	if err != nil {
		return err
	}
	defer srv.Close()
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
	if err = srv.UpgradeService().RecordRunningInstallation(startCtx); err != nil {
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

func firstString(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// Stop every loop before releasing its database and temporary files.
func startServiceWorkers(parent context.Context, mode string, srv *app.Server) func() {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	// Pick up settings saved by another process (api and workers can run separately).
	workers.Go(func() { environment.RunRuntimeSettingsRefresh(ctx, srv.DB, environment.RuntimeSettingsRefreshInterval) })
	if mode == "api" {
		// In api-only mode DB schedulers are disabled, so keep the host-local stage reaper active.
		workers.Go(func() { software.RunDownloadStageReaper(ctx) })
	} else {
		workers.Go(func() { srv.RunSchedulers(ctx) })
	}
	return func() { cancel(); workers.Wait() }
}
