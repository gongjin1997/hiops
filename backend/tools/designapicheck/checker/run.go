package checker

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"hiops/internal/openapi"
)

// Run executes the designapicheck CLI. Exit codes:
//   - 0: all active DESIGN.md /api/v1 references match OpenAPI
//   - 1: one or more inconsistencies found
//   - 2: invalid arguments or I/O error
func Run(args []string, collectDoc func() openapi.Document, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("designapicheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	docPath := fs.String("doc", "DESIGN.md", "设计文档路径")
	format := fs.String("format", "text", "输出格式：text 或 json")
	showAll := fs.Bool("all", false, "在 text 模式下输出完整提取清单与去重汇总")
	strictQuery := fs.Bool("strict-query", false, "将 OpenAPI 未声明的查询参数也视为失败项")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "用法：designapicheck [-doc DESIGN.md] [-format text|json] [-all] [-strict-query]")
		return 2
	}
	fmtName := strings.ToLower(strings.TrimSpace(*format))
	if fmtName != "text" && fmtName != "json" {
		fmt.Fprintf(stderr, "designapicheck: 不支持的输出格式 %q（仅支持 text 或 json）\n", *format)
		return 2
	}
	if collectDoc == nil {
		fmt.Fprintln(stderr, "designapicheck: 未提供 OpenAPI 文档收集器")
		return 2
	}

	raw, err := os.ReadFile(*docPath)
	if err != nil {
		fmt.Fprintf(stderr, "designapicheck: 读取文档失败：%v\n", err)
		return 2
	}

	doc := collectDoc()
	report := Check(*docPath, raw, doc, Options{StrictQuery: *strictQuery})

	switch fmtName {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "designapicheck: 序列化 JSON 失败：%v\n", err)
			return 2
		}
	default:
		WriteTextReport(stdout, report, *showAll)
	}

	if report.Summary.TotalFindings > 0 {
		return 1
	}
	return 0
}

// WriteTextReport writes a deterministic human-readable report to w.
func WriteTextReport(w io.Writer, r Report, showAll bool) {
	status := "PASS"
	if r.Summary.TotalFindings > 0 {
		status = "FAIL"
	}
	fmt.Fprintf(w, "%s designapicheck: 文档=%s OpenAPI=%d 路径/%d 操作 | 有效端点=%d（去重=%d，重复=%d） 前缀模板=%d 仅前缀=%d 注释=%d 历史=%d | 缺项=%d 查询提示=%d\n",
		status,
		r.DocPath,
		r.OpenAPIPaths,
		r.OpenAPIOps,
		r.Summary.ActiveEndpoints,
		r.Summary.UniqueEndpoints,
		r.Summary.DuplicateRefs,
		r.Summary.PrefixTemplates,
		r.Summary.PrefixOnly,
		r.Summary.Comments,
		r.Summary.Historical,
		r.Summary.TotalFindings,
		r.Summary.QueryAdvisories,
	)

	if len(r.Findings) > 0 {
		fmt.Fprintln(w, "\n[缺项与不一致]")
		for _, f := range r.Findings {
			fmt.Fprintf(w, "  L%-4d %-7s %-46s [%s] %s\n",
				f.Line,
				displayMethod(f.Method),
				f.NormalizedPath,
				f.Kind,
				f.Message,
			)
		}
	}

	if showAll {
		fmt.Fprintln(w, "\n[全部提取清单]")
		for _, ref := range r.References {
			extra := ""
			if len(ref.QueryParams) > 0 {
				extra += " query=" + strings.Join(ref.QueryParams, ",")
			}
			if ref.Shorthand {
				extra += " shorthand=true"
			}
			if ref.Reason != "" {
				extra += " reason=" + ref.Reason
			}
			fmt.Fprintf(w, "  L%-4d %-15s %-7s %-42s raw=%q%s\n",
				ref.Line,
				ref.Kind,
				displayMethod(ref.Method),
				ref.NormalizedPath,
				ref.Raw,
				extra,
			)
		}

		fmt.Fprintln(w, "\n[去重有效端点汇总]")
		for _, ue := range r.UniqueEndpoints {
			mark := "OK"
			if !ue.Matched {
				mark = "MISSING"
			}
			matched := ue.MatchedOpenAPI
			if matched == "" {
				matched = "-"
			}
			methods := strings.Join(ue.OpenAPIMethods, ",")
			if methods == "" {
				methods = "-"
			}
			queryInfo := ""
			if len(ue.QueryParams) > 0 {
				queryInfo = " query=" + strings.Join(ue.QueryParams, ",")
			}
			fmt.Fprintf(w, "  %-7s %-7s %-42s -> %-42s [%s] count=%d lines=%s%s\n",
				mark,
				displayMethod(ue.Method),
				ue.NormalizedPath,
				matched,
				methods,
				ue.Count,
				joinInts(ue.Lines),
				queryInfo,
			)
		}

		if len(r.QueryAdvisories) > 0 {
			fmt.Fprintln(w, "\n[查询参数未声明提示（非阻断，可用 -strict-query 升级为失败）]")
			for _, a := range r.QueryAdvisories {
				fmt.Fprintf(w, "  L%-4d %-7s %-42s %s\n",
					a.Line,
					displayMethod(a.Method),
					a.NormalizedPath,
					a.Message,
				)
			}
		}
	}
}

func displayMethod(method string) string {
	if method == "" {
		return "ANY"
	}
	return method
}

func joinInts(nums []int) string {
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}
