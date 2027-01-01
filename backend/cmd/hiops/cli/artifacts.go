package cli

import (
	"context"
	"errors"
	"io"
	"os"

	"hiops/internal/artifact"
	"hiops/internal/conf"
	"hiops/internal/environment"
	"hiops/internal/outbound"
)

// Called by the offline instance scripts. The backup stream contains no
// credentials, endpoints, filenames or absolute server paths.
func runAdminArtifacts(args []string, stdout io.Writer) error {
	const usage = "hiops admin artifacts export > artifacts.bin | hiops admin artifacts restore < artifacts.bin"
	if len(args) == 1 && isHelpArg(args[0]) {
		_, err := io.WriteString(stdout, usage+"\n请用 scripts/backup 和 scripts/restore 同步保存数据库和制品。恢复只允许写入临时候选库。\n")
		return err
	}
	if len(args) != 1 || (args[0] != "export" && args[0] != "restore") {
		return errors.New(usage)
	}
	cfg, sec, err := conf.LoadDefault("")
	if err != nil {
		return err
	}
	db, err := openAdminDB(cfg, sec)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx := context.Background()
	if args[0] == "restore" {
		var candidate bool
		if err := db.QueryRowContext(ctx, "SELECT current_database()='hiops_restore_candidate'").Scan(&candidate); err != nil {
			return err
		}
		if !candidate {
			return errors.New("制品恢复只允许写入独立的恢复候选库")
		}
		return artifact.RestoreLocal(ctx, db, os.Stdin)
	}
	if f, ok := stdout.(*os.File); ok {
		if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return errors.New("请将制品数据重定向到备份文件")
		}
	}
	// Endpoint policy lookups run independently of the snapshot cursor.
	db.SetMaxOpenConns(3)
	outbound.SetDefaultCache(environment.DBOutboundCache(db))
	outbound.SetPlatformRegisteredProvider(func(c context.Context, purpose string) []string {
		return environment.PlatformRegisteredEndpoints(c, db, purpose)
	})
	return (artifact.Store{DB: db, Key: sec.CredentialKey}).Export(ctx, stdout)
}
