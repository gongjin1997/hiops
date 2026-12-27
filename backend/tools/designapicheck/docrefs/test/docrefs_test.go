package docrefs_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/tools/designapicheck/docrefs"
)

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	base := map[string]string{
		"DESIGN.md":           "# 设计\n\n## 表格\n\n## 加载、空、出错、无权限\n\n```md\n## 只是例子\n```\n",
		"docs/design/页面设计.md": "# 页面设计\n\n## 主机资产\n",
	}
	for name, text := range files {
		base[name] = text
	}
	for name, text := range base {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCheckReportsBrokenReferences(t *testing.T) {
	cases := []struct {
		name, file, text, want string
	}{
		{"章节存在", "frontend/src/a.ts", "// 列宽（DESIGN.md「表格」「加载、空、出错、无权限」、页面设计「主机资产」）", ""},
		{"章节不存在", "frontend/src/a.ts", "// ok\n// DESIGN.md「表格」「表单」", "frontend/src/a.ts:2: DESIGN.md 没有“表单”这一节"},
		{"代码块里的标题不算", "backend/internal/a.go", "// DESIGN.md「只是例子」", "没有“只是例子”这一节"},
		{"页面不存在", "backend/internal/a.go", "// 页面设计.md「主机」", "docs/design/页面设计.md 没有“主机”这一节"},
		{"用了编号", "frontend/src/a.css", "/* DESIGN.md 5.6 */", "用了章节编号"},
		{"用了带符号的编号", "backend/internal/a.go", "// DESIGN.md §2.3", "用了章节编号"},
		{"构建产物不看", "frontend/src/dist/a.js", "// DESIGN.md 5.6", ""},
		{"链接和锚点都对", "README.md", "[表格](DESIGN.md#表格) [空](DESIGN.md#加载空出错无权限) [外部](https://example.com/x#y)", ""},
		{"链接的文件不存在", "README.md", "[x](docs/没有.md)", "链接的文件不存在：docs/没有.md"},
		{"锚点不存在", "docs/架构.md", "[x](../DESIGN.md#表单)", "DESIGN.md 里没有锚点 #表单"},
		{"本页锚点不存在", "README.md", "# 说明\n\n[x](#没有)", "README.md 里没有锚点 #没有"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := docrefs.Check(tree(t, map[string]string{tc.file: tc.text}))
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(findings) != 0 {
					t.Fatalf("不该报错：%v", findings)
				}
				return
			}
			if len(findings) != 1 || !strings.Contains(findings[0].String(), tc.want) {
				t.Fatalf("得到 %v，想要一处包含 %q", findings, tc.want)
			}
		})
	}
}

func TestRunExitCodes(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := docrefs.Run(tree(t, nil), &out, &errOut); code != 0 || !strings.Contains(out.String(), "PASS docrefs") {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
	out.Reset()
	bad := tree(t, map[string]string{"backend/cmd/a.go": "// DESIGN.md「没有」"})
	if code := docrefs.Run(bad, &out, &errOut); code != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), "FAIL docrefs: 1 处") {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
}

// The repository itself must pass, so a renamed heading fails here and in CI.
func TestRepositoryReferences(t *testing.T) {
	findings, err := docrefs.Check("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		t.Error(f)
	}
}
