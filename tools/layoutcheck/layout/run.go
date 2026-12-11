package layout

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Run is the layoutcheck command. It returns the process exit code: 0 when
// the tree matches the rules and the baseline, 1 when it does not, 2 when
// the command cannot run.
func Run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("layoutcheck", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", ".", "仓库根目录")
	baselinePath := flags.String("baseline", "tools/layout.baseline", "基线文件，相对 root 或绝对路径")
	max := flags.Int("max", DefaultMaxFiles, "一个目录直接包含的代码文件上限")
	write := flags.Bool("write-baseline", false, "按当前目录收紧基线：只删除或调低条目")
	initial := flags.Bool("init", false, "首次建立基线；基线文件已存在时拒绝")
	listShims := flags.Bool("list-shims", false, "列出当前检测到的跨包别名与一行转发函数汇总")
	listShimsDetail := flags.Bool("list-shims-detail", false, "逐条列出当前检测到的跨包别名与一行转发函数位置")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 || *max < 1 || (*write && *initial) {
		fmt.Fprintln(stderr, "用法：layoutcheck [-root 目录] [-baseline 文件] [-max N] [-write-baseline | -init | -list-shims | -list-shims-detail]")
		return 2
	}
	path := *baselinePath
	if !filepath.IsAbs(path) {
		path = filepath.Join(*root, path)
	}
	report, err := Scan(*root)
	if err != nil {
		fmt.Fprintf(stderr, "layoutcheck: 扫描失败：%v\n", err)
		return 2
	}
	if *listShims || *listShimsDetail {
		var aliasTotal, fwdTotal int
		for _, n := range report.Aliases {
			aliasTotal += n
		}
		for _, n := range report.Forwarders {
			fwdTotal += n
		}
		fmt.Fprintf(stdout, "跨包别名合计 %d 个，一行转发函数合计 %d 个\n", aliasTotal, fwdTotal)
		if *listShimsDetail {
			for _, item := range report.Shims {
				fmt.Fprintf(stdout, "%s %s:%d %s\n", item.Kind, item.File, item.Line, item.Name)
			}
			return 0
		}
		for _, dir := range sortedKeys(report.Aliases) {
			fmt.Fprintf(stdout, "alias %s %d\n", dir, report.Aliases[dir])
		}
		for _, dir := range sortedKeys(report.Forwarders) {
			fmt.Fprintf(stdout, "forwarder %s %d\n", dir, report.Forwarders[dir])
		}
		return 0
	}

	if *initial {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(stderr, "layoutcheck: 基线 %s 已存在；-init 只用于首次建立，之后只能用 -write-baseline 收紧\n", *baselinePath)
			return 2
		}
		b, findings := Initial(report, *max)
		if len(findings) > 0 {
			return fail(stderr, findings, "存在任何基线都不能豁免的违规，先修正再建立基线")
		}
		return save(stdout, stderr, path, *baselinePath, b)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "layoutcheck: 读取基线失败：%v\n", err)
		return 2
	}
	b, err := ParseBaseline(data)
	if err != nil {
		fmt.Fprintf(stderr, "layoutcheck: %s：%v\n", *baselinePath, err)
		return 2
	}
	if *write {
		tight, findings := Shrink(report, b, *max)
		if len(findings) > 0 {
			return fail(stderr, findings, "基线只能缩减，不能用来接纳新的违规；先按规则修正，基线未改动")
		}
		return save(stdout, stderr, path, *baselinePath, tight)
	}
	if findings := Check(report, b, *max); len(findings) > 0 {
		return fail(stderr, findings, "目录规则见 docs/开发指南.md 第 5 节，代码样例见 examples/")
	}
	dirs, tests, testdata := b.Len()
	aliases, forwarders := b.ShimTotals()
	fmt.Fprintf(stdout, "layoutcheck: 通过（待拆分目录 %d 个、待迁入 test/ 的测试文件 %d 个、测试数据目录 %d 个、跨包别名 %d 个、一行转发 %d 个，均在基线内）\n", dirs, tests, testdata, aliases, forwarders)
	return 0
}

func fail(stderr io.Writer, findings []Finding, hint string) int {
	for _, f := range findings {
		fmt.Fprintln(stderr, f)
	}
	fmt.Fprintf(stderr, "layoutcheck: %d 处不符合目录规则。%s\n", len(findings), hint)
	return 1
}

func save(stdout, stderr io.Writer, path, name string, b Baseline) int {
	if err := os.WriteFile(path, b.Format(), 0o644); err != nil {
		fmt.Fprintf(stderr, "layoutcheck: 写入基线失败：%v\n", err)
		return 2
	}
	dirs, tests, testdata := b.Len()
	aliases, forwarders := b.ShimTotals()
	fmt.Fprintf(stdout, "layoutcheck: 已写入 %s（目录 %d 条、测试文件 %d 条、测试数据 %d 条、跨包别名 %d 个、一行转发 %d 个）\n", name, dirs, tests, testdata, aliases, forwarders)
	return 0
}
