package cli

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"hiops/internal/app"
	"hiops/internal/audit"
	"hiops/internal/conf"
	"hiops/internal/iam"
	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
)

const adminUsage = "用法: hiops admin <config check|init|reset-password|key rotate|verify> [--config <配置文件>]"

func writeAdminHelp(w io.Writer) error {
	_, err := io.WriteString(w, `平台管理命令（hiops admin）

用法:
  hiops admin <子命令> [参数]

子命令:
  config check    校验配置文件、环境变量与密钥文件并输出脱敏摘要
  init            初始化数据库架构与首个平台管理员账号，并写出 0600 初始口令文件
  reset-password  离线重置指定本地账号口令并吊销全部活跃会话
  key rotate      使用新主密钥全库重加密所有密文凭据
  verify          校验全库凭据密文与审计日志签名完整性

查看各子命令详细参数:
  hiops admin <子命令> --help
`)
	return err
}

func runAdmin(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(adminUsage)
	}
	if isHelpArg(args[0]) {
		return writeAdminHelp(stdout)
	}
	switch {
	case len(args) >= 2 && args[0] == "config" && args[1] == "check":
		return runAdminConfigCheck(args[2:], stdout)
	case args[0] == "init":
		return runAdminInit(args[1:], stdout)
	case args[0] == "reset-password":
		return runAdminResetPassword(args[1:], stdout)
	case len(args) >= 2 && args[0] == "key" && args[1] == "rotate":
		return runAdminKeyRotate(args[2:], stdout)
	case args[0] == "verify":
		return runAdminVerify(args[1:], stdout)
	default:
		return errors.New(adminUsage)
	}
}

func runAdminConfigCheck(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("hiops admin config check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var configPath string
	fs.StringVar(&configPath, "config", "", "hiops.yaml 配置文件路径")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeSubcommandHelp(stdout, "hiops admin config check [--config <配置文件>]", "校验配置项与密钥文件合法性并打印脱敏摘要", fs, "")
		}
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

func openAdminDB(cfg conf.Config, sec conf.Secrets) (*sql.DB, error) {
	if strings.TrimSpace(sec.DatabaseURL) == "" {
		return nil, errors.New("请配置 database.url_file / HIOPS_DATABASE_URL_FILE（或不含密码的 database.url / HIOPS_DATABASE_URL）")
	}
	db, err := sql.Open("postgres", sec.DatabaseURL)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(cfg.Database.MaxOpenConns)
	db.SetMaxIdleConns(cfg.Database.MaxIdleConns)
	db.SetConnMaxLifetime(30 * time.Minute)
	return db, nil
}

func writeProtectedPasswordFile(path, password string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("请通过 --password-file 指定受保护的口令输出文件路径（不会在终端回显口令）")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("创建口令文件目录失败: %w", err)
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝写入符号链接路径 %s", path)
		}
		return fmt.Errorf("受保护口令文件已存在，请先移除或指定新路径: %s", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("检查口令文件路径失败: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return fmt.Errorf("创建受保护口令文件失败: %w", err)
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("设置口令文件权限 0600 失败: %w", err)
	}
	_, writeErr := io.WriteString(f, password+"\n")
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(path)
		return fmt.Errorf("写入受保护口令文件失败: %w", writeErr)
	}
	if syncErr != nil {
		_ = os.Remove(path)
		return fmt.Errorf("落盘受保护口令文件失败: %w", syncErr)
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return fmt.Errorf("关闭受保护口令文件失败: %w", closeErr)
	}
	return nil
}

func checkSchemaUpToDate(ctx context.Context, db *sql.DB) error {
	migs := app.SchemaMigrations()
	want := migs[len(migs)-1].Version
	var hasTable bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('store_schema_versions') IS NOT NULL`).Scan(&hasTable); err != nil {
		return fmt.Errorf("检查数据库迁移版本失败: %w", err)
	}
	if !hasTable {
		return fmt.Errorf("数据库尚未初始化（缺少 store_schema_versions，需要迁移至 v%d），请先执行迁移后再轮换凭据密钥", want)
	}
	var current int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM store_schema_versions`).Scan(&current); err != nil {
		return fmt.Errorf("读取当前数据库迁移版本失败: %w", err)
	}
	if current < want {
		return fmt.Errorf("当前数据库架构版本为 v%d，低于当前程序要求的 v%d，请先完成数据库迁移后再轮换凭据密钥", current, want)
	}
	if current > want {
		return fmt.Errorf("当前数据库架构版本为 v%d，高于当前程序支持的版本 v%d，请使用匹配版本的程序执行轮换", current, want)
	}
	return nil
}

func runAdminInit(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("hiops admin init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var configPath, username, displayName, passwordFile string
	fs.StringVar(&configPath, "config", "", "hiops.yaml 配置文件路径")
	fs.StringVar(&username, "username", "admin", "初始平台管理员用户名")
	fs.StringVar(&displayName, "name", "平台管理员", "初始平台管理员显示名称")
	fs.StringVar(&passwordFile, "password-file", "", "受保护的初始口令输出文件路径（权限 0600）")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeSubcommandHelp(stdout, "hiops admin init [--config <配置文件>] [--username admin] [--name 平台管理员] [--password-file <路径>]", "初始化数据库并创建首个平台管理员账号（未传 --password-file 时写入配置中的 initial_admin_password_file）", fs, "  hiops admin init --config /etc/hiops/hiops.yaml --password-file /etc/hiops/initial-admin.pass")
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("用法: hiops admin init [--config <配置文件>] [--username admin] [--name 平台管理员] --password-file <路径>")
	}
	cfg, sec, err := conf.LoadForInit(configPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(passwordFile) == "" {
		passwordFile = strings.TrimSpace(cfg.Security.InitialAdminPasswordFile)
	}
	if strings.TrimSpace(passwordFile) == "" {
		return errors.New("请通过 --password-file 指定受保护的口令输出文件路径（不会在终端回显口令）")
	}
	auditSigner, err := audit.ParseAuditSigner(sec.AuditHMACKey, cfg.Audit.GMHMACEnabled, sec.AuditGMHMACKey)
	if err != nil {
		return err
	}
	db, err := openAdminDB(cfg, sec)
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := app.MigrateSchema(ctx, db, ""); err != nil {
		return err
	}
	audit.SetActiveAuditSigner(auditSigner)
	wroteFile := false
	res, err := iam.AdminInitAccount(ctx, db, username, displayName, "", func(pw string) error {
		if err := writeProtectedPasswordFile(passwordFile, pw); err != nil {
			return err
		}
		wroteFile = true
		return nil
	})
	if err != nil {
		if wroteFile {
			_ = os.Remove(passwordFile)
		}
		return err
	}
	_, err = fmt.Fprintf(stdout, "已初始化平台管理员账号 username=%s id=%s，随机初始口令已写入受保护文件 %s（0600，首次登录必须修改口令）\n",
		res.Username, res.UserID, passwordFile)
	return err
}

func runAdminResetPassword(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("hiops admin reset-password", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var configPath, username, passwordFile string
	fs.StringVar(&configPath, "config", "", "hiops.yaml 配置文件路径")
	fs.StringVar(&username, "username", "", "要重置口令的本地账号用户名")
	fs.StringVar(&passwordFile, "password-file", "", "受保护的新口令输出文件路径（权限 0600）")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeSubcommandHelp(stdout, "hiops admin reset-password --username <用户名> --password-file <路径> [--config <配置文件>]", "离线重置本地用户口令并吊销所有活跃会话", fs, "")
		}
		return err
	}
	if fs.NArg() != 0 || strings.TrimSpace(username) == "" || strings.TrimSpace(passwordFile) == "" {
		return errors.New("用法: hiops admin reset-password --username <用户名> --password-file <受保护文件路径> [--config <配置文件>]")
	}
	cfg, sec, err := conf.LoadDefault(configPath)
	if err != nil {
		return err
	}
	auditSigner, err := audit.ParseAuditSigner(sec.AuditHMACKey, cfg.Audit.GMHMACEnabled, sec.AuditGMHMACKey)
	if err != nil {
		return err
	}
	db, err := openAdminDB(cfg, sec)
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := audit.InitAuditStorage(ctx, db); err != nil {
		return err
	}
	audit.SetActiveAuditSigner(auditSigner)
	wroteFile := false
	res, err := iam.AdminResetPassword(ctx, db, username, func(pw string) error {
		if err := writeProtectedPasswordFile(passwordFile, pw); err != nil {
			return err
		}
		wroteFile = true
		return nil
	})
	if err != nil {
		if wroteFile {
			_ = os.Remove(passwordFile)
		}
		return err
	}
	_, err = fmt.Fprintf(stdout, "已重置账号 username=%s id=%s 的口令并吊销 %d 个会话，新口令已写入受保护文件 %s（0600，下次登录必须修改口令）\n",
		res.Username, res.UserID, res.RevokedSessions, passwordFile)
	return err
}

func runAdminKeyRotate(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("hiops admin key rotate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var configPath string
	var batchSize int
	fs.StringVar(&configPath, "config", "", "hiops.yaml 配置文件路径")
	fs.IntVar(&batchSize, "batch", rotate.DefaultBatchSize, "每事务批次大小（1-10000）")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeSubcommandHelp(stdout, "hiops admin key rotate [--config <配置文件>] [--batch 100]", "将全库加密凭据批量轮换至当前主密钥", fs, "")
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("用法: hiops admin key rotate [--config <配置文件>] [--batch 100]")
	}
	if err := rotate.ValidateBatchSize(batchSize); err != nil {
		return err
	}
	cfg, sec, err := conf.LoadDefault(configPath)
	if err != nil {
		return err
	}
	if err := conf.ValidateRequiredForRun(cfg, sec); err != nil {
		return err
	}
	kr, err := keyring.ParseSpec(sec.CredentialKey)
	if err != nil {
		return err
	}
	auditSigner, err := audit.ParseAuditSigner(sec.AuditHMACKey, cfg.Audit.GMHMACEnabled, sec.AuditGMHMACKey)
	if err != nil {
		return err
	}
	db, err := openAdminDB(cfg, sec)
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	if err := checkSchemaUpToDate(ctx, db); err != nil {
		return err
	}
	if err := audit.InitAuditStorage(ctx, db); err != nil {
		return err
	}
	audit.SetActiveAuditSigner(auditSigner)

	report, err := rotate.RotateAll(ctx, db, kr, "", batchSize)
	if err != nil {
		_ = audit.RecordPlatform(ctx, db, audit.Event{
			ActorType:    "system",
			ActorID:      "cli-admin",
			ActorName:    "hiops admin key rotate",
			Action:       "admin.key.rotate",
			ResourceType: "keyring",
			ResourceID:   kr.Active(),
			Outcome:      "failure",
			Detail: map[string]any{
				"activeKeyId":  kr.Active(),
				"rotatedSoFar": report.TotalRotated,
				"error":        err.Error(),
			},
		})
		return err
	}
	if err := audit.RecordPlatform(ctx, db, audit.Event{
		ActorType:    "system",
		ActorID:      "cli-admin",
		ActorName:    "hiops admin key rotate",
		Action:       "admin.key.rotate",
		ResourceType: "keyring",
		ResourceID:   report.ActiveKeyID,
		Outcome:      "success",
		Detail: map[string]any{
			"activeKeyId":  report.ActiveKeyID,
			"totalRotated": report.TotalRotated,
			"stores":       report.Stores,
		},
	}); err != nil {
		return fmt.Errorf("凭据轮换已完成（%d 条），但写入平台审计失败: %w", report.TotalRotated, err)
	}
	_, _ = fmt.Fprintf(stdout, "凭据密钥轮换完成：activeKeyId=%s totalRotated=%d\n", report.ActiveKeyID, report.TotalRotated)
	for _, st := range report.Stores {
		if st.Rotated > 0 {
			_, _ = fmt.Fprintf(stdout, "  [%s] %s: rotated=%d\n", st.Scope, st.Store, st.Rotated)
		}
	}
	return nil
}

func runAdminVerify(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("hiops admin verify", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var configPath string
	fs.StringVar(&configPath, "config", "", "hiops.yaml 配置文件路径")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeSubcommandHelp(stdout, "hiops admin verify [--config <配置文件>]", "校验全库密文凭据与审计日志 HMAC 签名完整性", fs, "")
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("用法: hiops admin verify [--config <配置文件>]")
	}
	cfg, sec, err := conf.LoadDefault(configPath)
	if err != nil {
		return err
	}
	if err := conf.ValidateRequiredForRun(cfg, sec); err != nil {
		return err
	}
	kr, err := keyring.ParseSpec(sec.CredentialKey)
	if err != nil {
		return err
	}
	auditSigner, err := audit.ParseAuditSigner(sec.AuditHMACKey, cfg.Audit.GMHMACEnabled, sec.AuditGMHMACKey)
	if err != nil {
		return err
	}
	db, err := openAdminDB(cfg, sec)
	if err != nil {
		return err
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	credReport, err := rotate.VerifyAll(ctx, db, kr, "")
	if err != nil {
		return err
	}
	auditReport, err := audit.VerifyAllAuditTables(ctx, db, auditSigner)
	if err != nil {
		return err
	}

	_, _ = fmt.Fprintf(stdout, "Hand Infra OPS 数据校验报告:\n")
	_, _ = fmt.Fprintf(stdout, "  凭据密文: activeKeyId=%s total=%d active=%d legacy=%d failed=%d\n",
		credReport.ActiveKeyID, credReport.TotalChecked, credReport.ActiveCount, credReport.LegacyCount, credReport.FailedCount)
	for _, f := range credReport.Failures {
		_, _ = fmt.Fprintf(stdout, "    [失败] [%s] %s row=%s owner=%s: %s\n", f.Scope, f.Store, f.RowID, f.Owner, f.Error)
	}
	var inFlightTotal int64
	if len(credReport.InFlightWorkInputs) > 0 {
		keys := make([]string, 0, len(credReport.InFlightWorkInputs))
		for k, n := range credReport.InFlightWorkInputs {
			keys = append(keys, k)
			inFlightTotal += n
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%d", k, credReport.InFlightWorkInputs[k]))
		}
		_, _ = fmt.Fprintf(stdout, "  在途加密暂存任务: total=%d (%s)（移除旧密钥前请确认在途任务为 0）\n", inFlightTotal, strings.Join(parts, ", "))
	} else {
		_, _ = fmt.Fprintf(stdout, "  在途加密暂存任务: total=0\n")
	}
	_, _ = fmt.Fprintf(stdout, "  平台审计 (audit_platform_logs): total=%d verified=%d unsigned=%d invalid=%d\n",
		auditReport.Platform.Total, auditReport.Platform.Verified, auditReport.Platform.Unsigned, auditReport.Platform.Invalid)
	if auditReport.Platform.FirstFailure != "" {
		_, _ = fmt.Fprintf(stdout, "    [失败] 首个异常记录: %s\n", auditReport.Platform.FirstFailure)
	}
	_, _ = fmt.Fprintf(stdout, "  环境审计 (audit_env_events): total=%d verified=%d unsigned=%d invalid=%d\n",
		auditReport.Env.Total, auditReport.Env.Verified, auditReport.Env.Unsigned, auditReport.Env.Invalid)
	if auditReport.Env.FirstFailure != "" {
		_, _ = fmt.Fprintf(stdout, "    [失败] 首个异常记录: %s\n", auditReport.Env.FirstFailure)
	}

	if !credReport.OK() || auditReport.HasInvalid() {
		return fmt.Errorf("数据校验未通过：凭据解开失败 %d 条，审计签名无效 %d 条",
			credReport.FailedCount, auditReport.Platform.Invalid+auditReport.Env.Invalid)
	}
	_, _ = fmt.Fprintln(stdout, "PASS 数据校验全部通过")
	return nil
}
