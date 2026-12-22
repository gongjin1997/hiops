package httpx_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The 500 envelope discards the supplied message. Reject constructing it
// from diagnostics anyway, including direct writes that bypass the envelope.
func rawHTTPCalls(name string, src any, includeRejections bool) ([]token.Position, error) {
	set := token.NewFileSet()
	f, err := parser.ParseFile(set, name, src, 0)
	if err != nil {
		return nil, err
	}
	imports := map[string]string{}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		alias := filepath.Base(p)
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		imports[alias] = p
	}
	ident := func(x ast.Expr) string {
		if id, ok := ast.Unparen(x).(*ast.Ident); ok {
			return id.Name
		}
		return ""
	}
	fn := func(x ast.Expr) string {
		if sel, ok := ast.Unparen(x).(*ast.SelectorExpr); ok {
			return imports[ident(sel.X)] + "." + sel.Sel.Name
		}
		if f.Name.Name == "httpx" {
			return "hiops/internal/httpx." + ident(x)
		}
		return ""
	}
	internal := func(x ast.Expr) bool {
		if lit, ok := ast.Unparen(x).(*ast.BasicLit); ok && lit.Kind == token.INT {
			n, err := strconv.ParseInt(lit.Value, 0, 64)
			return err == nil && n == 500
		}
		return fn(x) == "net/http.StatusInternalServerError"
	}
	raw := func(args []ast.Expr) bool {
		for _, arg := range args {
			found := ident(arg) == "err"
			ast.Inspect(arg, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.FuncLit:
					return false
				case *ast.CallExpr:
					if s, ok := ast.Unparen(v.Fun).(*ast.SelectorExpr); ok && s.Sel.Name == "Error" && len(v.Args) == 0 {
						found = true
					}
					switch fn(v.Fun) {
					case "fmt.Sprint", "fmt.Sprintf", "fmt.Sprintln":
						for _, a := range v.Args {
							if ident(a) == "err" {
								found = true
							}
						}
					}
				case *ast.KeyValueExpr:
					if ident(v.Value) == "err" {
						found = true
					}
				}
				return !found
			})
			if found {
				return true
			}
		}
		return false
	}
	var hits []token.Position
	// Each lexical branch inherits the preceding WriteHeader on its own
	// writer. Do not carry status out of a branch or into another function.
	var walk func(ast.Node, map[string]bool)
	walk = func(root ast.Node, headers map[string]bool) {
		ast.Inspect(root, func(n ast.Node) bool {
			if n != root {
				switch n.(type) {
				case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
					walk(n, maps.Clone(headers))
					return false
				case *ast.FuncLit:
					walk(n, map[string]bool{})
					return false
				}
			}
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) == 0 {
				return true
			}
			args := c.Args
			key := fn(c.Fun)
			var values []ast.Expr
			switch key {
			case "hiops/internal/httpx.Fail", "hiops/internal/httpx.FailCode", "hiops/internal/httpx.FailGate", "hiops/internal/httpx.WriteJSON":
				if len(args) >= 3 && internal(args[1]) {
					values = args[2:]
				}
			case "net/http.Error":
				if len(args) == 3 && internal(args[2]) {
					values = args[1:2]
				}
			case "fmt.Fprint", "fmt.Fprintf", "fmt.Fprintln", "io.WriteString":
				if headers[ident(args[0])] {
					values = args[1:]
				}
			default:
				if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
					w := ident(sel.X)
					switch sel.Sel.Name {
					case "WriteHeader":
						if w != "" && len(args) == 1 {
							headers[w] = internal(args[0])
						}
					case "Write", "WriteString":
						if headers[w] {
							values = args
						}
					case "Encode":
						if enc, ok := sel.X.(*ast.CallExpr); ok && fn(enc.Fun) == "encoding/json.NewEncoder" && len(enc.Args) == 1 && headers[ident(enc.Args[0])] {
							values = args
						}
					}
				}
			}
			// Also detect the raw err.Error() pattern from the 4xx/502 audit,
			// including concatenation, multiline expressions and import aliases.
			// Explicit package sentinels (ErrName) are public business messages.
			unsafe := raw(values)
			if includeRejections {
				switch key {
				case "hiops/internal/httpx.Rejection", "hiops/internal/httpx.Rejectf":
					// These texts reach the user, so another error must not be part of them.
					unsafe = raw(args)
				}
			}
			if includeRejections && len(args) >= 3 {
				switch key {
				case "hiops/internal/httpx.Fail", "hiops/internal/httpx.FailCode", "hiops/internal/httpx.FailGate", "hiops/internal/httpx.FailField":
					for _, arg := range args[2:] {
						ast.Inspect(arg, func(n ast.Node) bool {
							call, ok := n.(*ast.CallExpr)
							if !ok || len(call.Args) != 0 {
								return true
							}
							sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
							if ok && sel.Sel.Name == "Error" {
								receiver := strings.ToLower(ident(sel.X))
								if strings.HasSuffix(receiver, "err") || receiver == "cause" {
									unsafe = true
								}
							}
							return !unsafe
						})
					}
				}
			}
			if unsafe {
				hits = append(hits, set.Position(c.Pos()))
			}
			return true
		})
	}
	walk(f, map[string]bool{})
	return hits, nil
}

func TestE03NoRawInternalErrors(t *testing.T) {
	for _, dir := range []string{"internal", "cmd"} {
		root := filepath.Join("..", "..", "..", dir)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "test" || d.Name() == "testdata" || d.Name() == "vendor" || d.Name() == "dist" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			hits, err := rawHTTPCalls(path, nil, true)
			if err != nil {
				return err
			}
			for _, pos := range hits {
				t.Errorf("%s: 响应不能直接写入原始错误，请使用安全的业务提示或 httpx.InternalError", pos)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestE03GuardExamples(t *testing.T) {
	const prefix = `package sample
import (
 h "net/http"
 x "hiops/internal/httpx"
 "fmt"
 "encoding/json"
 "io"
)
func run(w, other h.ResponseWriter, err error, status int){
`
	for _, tc := range []struct {
		name, body string
		hit        bool
	}{
		{"multiline", "x.Fail(w,\n h.StatusInternalServerError,\n err.Error())", true},
		{"code", `x.FailCode(w,500,"INTERNAL_ERROR","failed",map[string]any{"reason":err.Error()})`, true},
		{"gate", `x.FailGate(w,500,"detail "+err.Error(),nil)`, true},
		{"json", `x.WriteJSON(w,500,map[string]any{"message":err.Error()})`, true},
		{"http", `h.Error(w,fmt.Sprintf("%v",err),500)`, true},
		{"header", `w.WriteHeader(h.StatusInternalServerError); w.Write([]byte(err.Error()))`, true},
		{"encode", `w.WriteHeader(500); _=json.NewEncoder(w).Encode(err.Error())`, true},
		{"print", `w.WriteHeader(500); fmt.Fprintln(w,err)`, true},
		{"nested", `w.WriteHeader(500); if err!=nil {io.WriteString(w,err.Error())}`, true},
		{"standard", `x.InternalError(w,err)`, false},
		{"fixed", `x.Fail(w,500,"请稍后重试")`, false},
		{"business", `x.Fail(w,status,err.Error()); h.Error(w,err.Error(),409)`, false},
		{"sanitized", `x.Fail(w,500,safeMessage(err))`, false},
		{"nested-error", `x.Fail(w,500,fmt.Sprintf("%s",cause.Error()))`, true},
		{"other-writer", `w.WriteHeader(500); fmt.Fprint(other,err.Error())`, false},
		{"other-branch", `if err!=nil {w.WriteHeader(500);return}; fmt.Fprint(w,err.Error())`, false},
		{"closure", `w.WriteHeader(500); _=func(){fmt.Fprint(w,err.Error())}`, false},
		{"comment", `/* x.Fail(w,500,err.Error()) */ fmt.Print(err.Error())`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits, err := rawHTTPCalls("sample.go", prefix+tc.body+"\n}", false)
			if err != nil || len(hits) > 1 || (len(hits) == 1) != tc.hit {
				t.Fatalf("hits=%v err=%v", hits, err)
			}
		})
	}
}

func TestE03GuardRejections(t *testing.T) {
	const prefix = `package example
import x "hiops/internal/httpx"
func run() {
`
	for _, tc := range []struct {
		body string
		hit  bool
	}{
		{`x.Fail(w, 422, err.Error())`, true},
		{`x.FailCode(w, 502, "UPSTREAM", "请求失败"+upstreamErr.Error(), nil)`, true},
		{`x.FailField(w, "endpoint",
			oerr.Error())`, true},
		{`x.Fail(w, 403, stack.ErrCheckDenied.Error())`, false},
		{`x.Fail(w, 409, x.PublicMessage(w, err, "发生冲突"))`, false},
		{`return x.Rejection(err.Error())`, true},
		{`return x.Rejectf("读取 %s 失败: %v", name, err)`, true},
		{`return x.Rejectf("读取 %s 失败: %s", name, readErr.Error())`, true},
		{`return fmt.Errorf("%w: %w", x.Rejectf("读取 %s 失败", name), err)`, false},
	} {
		hits, err := rawHTTPCalls("example.go", prefix+tc.body+"\n}", true)
		if err != nil || (len(hits) != 0) != tc.hit {
			t.Fatalf("body=%s hits=%v err=%v", tc.body, hits, err)
		}
	}
}
