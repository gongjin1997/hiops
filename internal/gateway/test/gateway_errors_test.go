package gateway_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// Scan production literals, not comments, SQL text, or test diagnostics.
func TestGatewayChineseErrors(t *testing.T) {
	files, err := filepath.Glob("../*.go")
	if err != nil || len(files) == 0 {
		t.Fatal("gateway sources unavailable", err)
	}
	fs := token.NewFileSet()
	word := regexp.MustCompile("[A-Za-z]{3,}")
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fs, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			idx := -1
			switch fn := call.Fun.(type) {
			case *ast.SelectorExpr:
				if p, ok := fn.X.(*ast.Ident); ok {
					switch p.Name + "." + fn.Sel.Name {
					case "fmt.Errorf", "errors.New":
						idx = 0
					case "http.Error":
						idx = 1
					case "httpx.Fail", "httpx.FailField":
						idx = 2
					case "httpx.FailCode":
						idx = 3
					}
				}
			case *ast.Ident:
				if fn.Name == "failed" || fn.Name == "auxiliaryError" {
					idx = 1
				}
			}
			if idx < 0 || idx >= len(call.Args) {
				return true
			}
			if lit, ok := call.Args[idx].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				msg, err := strconv.Unquote(lit.Value)
				if err != nil || msg == "" || word.MatchString(msg) && !strings.ContainsFunc(msg, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
					t.Errorf("%s: 缺少中文错误说明", fs.Position(lit.Pos()))
				}
			}
			return true
		})
	}
}
