package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"os"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
	"liveops/internal/legacydelivery"
	"liveops/internal/platform"
)

func runImport(ctx context.Context, db *sql.DB, command string, args []string, out io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	target := platform.ImportTarget{
		InstalledEnvironment: os.Getenv("LIVEOPS_INSTALLED_ENVIRONMENT"),
		InstalledApp:         os.Getenv("LIVEOPS_LEGACY_APP_ID"),
	}
	flags.BoolVar(&target.Check, "check", false, "仅校验输入，回滚全部写入")
	flags.StringVar(&target.Environment, "environment", "", "系统设置里的目标环境 ID，默认使用安装环境")
	var sourceApp string
	var sourceApps []string
	inputName := "数据目录"
	switch command {
	case "import-cmdb-log":
		inputName = "日志 JSONL 文件"
		flags.StringVar(&sourceApp, "source-app", "", "原日志所属应用 ID，默认与目标应用一致")
	case "import-appdeploy-history":
		inputName = "原订单和作业 NDJSON 文件"
		flags.Func("source-app", "允许归入此环境的原应用 ID，可重复指定", func(value string) error {
			sourceApps = append(sourceApps, value)
			return nil
		})
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return fmt.Errorf("用法 liveops %s [选项] %s", command, inputName)
	}
	path := flags.Arg(0)
	var counts []legacydelivery.ImportCount
	var enrichedCSB int
	var enrichedDNS int
	var enrichedGauss int
	var enrichedReports int
	err := target.Run(ctx, db, func(tx *sql.Tx, app string) error {
		if command == "import-delivery" {
			var err error
			counts, err = legacydelivery.ImportDirectoryTx(ctx, tx, path)
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if command == "import-appdeploy-history" {
			result, err := legacyappmodel.ImportAppDeployESTx(ctx, tx, legacyappmodel.AppDeployESImportScope{
				App: app, SourceApps: sourceApps,
			}, f)
			enrichedCSB = result.Enriched
			enrichedDNS = result.DNSReceiptsEnriched
			enrichedGauss = result.GaussTasksEnriched
			enrichedReports = result.ReportReceiptsEnriched
			counts = []legacydelivery.ImportCount{{Table: "appdeploy_history", Inserted: result.Imported, Unchanged: result.Existing}}
			return err
		}
		if sourceApp == "" {
			sourceApp = app
		}
		inserted, unchanged, err := legacycmdb.ImportAuditLog(ctx, tx, f, sourceApp, app)
		counts = []legacydelivery.ImportCount{{Table: "cmdb_log", Inserted: inserted, Unchanged: unchanged}}
		return err
	})
	if err != nil {
		return err
	}
	for _, count := range counts {
		if _, err := fmt.Fprintf(out, "%s 新增=%d 相同=%d 校验模式=%t\n", count.Table, count.Inserted, count.Unchanged, target.Check); err != nil {
			return err
		}
	}
	if enrichedCSB > 0 {
		if _, err := fmt.Fprintf(out, "appdeploy_history CSB 回执补录=%d 校验模式=%t\n", enrichedCSB, target.Check); err != nil {
			return err
		}
	}
	if enrichedDNS > 0 {
		if _, err := fmt.Fprintf(out, "appdeploy_history DNS 回执补录=%d 校验模式=%t\n", enrichedDNS, target.Check); err != nil {
			return err
		}
	}
	if enrichedGauss > 0 {
		if _, err := fmt.Fprintf(out, "appdeploy_history Gauss 步骤补录=%d 校验模式=%t\n", enrichedGauss, target.Check); err != nil {
			return err
		}
	}
	if enrichedReports > 0 {
		_, err := fmt.Fprintf(out, "appdeploy_history 订购回报 HTTP 凭据补录=%d 校验模式=%t\n", enrichedReports, target.Check)
		return err
	}
	return nil
}
