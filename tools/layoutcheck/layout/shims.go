package layout

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strconv"
	"strings"
)

// ShimItem records one cross-package alias or one-line forwarder function.
type ShimItem struct {
	Kind string // "alias" or "forwarder"
	File string
	Line int
	Name string
}

var builtinIdents = map[string]bool{
	"append": true, "bool": true, "byte": true, "cap": true, "clear": true,
	"close": true, "complex": true, "complex64": true, "complex128": true,
	"copy": true, "delete": true, "error": true, "float32": true, "float64": true,
	"imag": true, "int": true, "int8": true, "int16": true, "int32": true,
	"int64": true, "len": true, "make": true, "max": true, "min": true,
	"new": true, "panic": true, "print": true, "println": true, "real": true,
	"recover": true, "rune": true, "string": true, "uint": true, "uint8": true,
	"uint16": true, "uint32": true, "uint64": true, "uintptr": true,
}

// scanGoShims inspects a single non-test Go source file and returns every
// cross-package alias (`type/const/var X = pkg.Y`) and one-line forwarder
// function (`func ... { [return] f(...) }`).
func scanGoShims(fullPath, relPath string) ([]ShimItem, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, fullPath, nil, 0)
	if err != nil {
		// go build reports syntax errors; skip here.
		return nil, nil
	}
	imports := map[string]bool{}
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p == "C" {
			continue
		}
		var name string
		if imp.Name != nil {
			name = imp.Name.Name
			if name == "_" || name == "." {
				continue
			}
		} else {
			name = path.Base(p)
			// Strip major-version suffix like /v2 when deriving default package identifier.
			if len(name) >= 2 && name[0] == 'v' && name[1] >= '0' && name[1] <= '9' {
				parent := path.Dir(p)
				if parent != "." && parent != "/" {
					name = path.Base(parent)
				}
			}
		}
		imports[name] = true
	}

	var items []ShimItem
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Assign.IsValid() && isImportedSelectorType(s.Type, imports) {
						items = append(items, ShimItem{
							Kind: "alias",
							File: relPath,
							Line: fset.Position(s.Pos()).Line,
							Name: s.Name.Name,
						})
					}
				case *ast.ValueSpec:
					if d.Tok != token.CONST && d.Tok != token.VAR {
						continue
					}
					for i, val := range s.Values {
						if i >= len(s.Names) || s.Names[i].Name == "_" {
							continue
						}
						if isImportedSelectorExpr(val, imports) {
							items = append(items, ShimItem{
								Kind: "alias",
								File: relPath,
								Line: fset.Position(s.Names[i].Pos()).Line,
								Name: s.Names[i].Name,
							})
						}
					}
				}
			}
		case *ast.FuncDecl:
			if isOneLineForwarder(d) {
				name := d.Name.Name
				if d.Recv != nil && len(d.Recv.List) > 0 {
					name = recvTypeName(d.Recv.List[0].Type) + "." + name
				}
				items = append(items, ShimItem{
					Kind: "forwarder",
					File: relPath,
					Line: fset.Position(d.Pos()).Line,
					Name: name,
				})
			}
		}
	}
	return items, nil
}

func isImportedSelectorExpr(expr ast.Expr, imports map[string]bool) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && imports[id.Name]
}

func isImportedSelectorType(expr ast.Expr, imports map[string]bool) bool {
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		return isImportedSelectorExpr(e, imports)
	case *ast.IndexExpr:
		return isImportedSelectorExpr(e.X, imports)
	case *ast.IndexListExpr:
		return isImportedSelectorExpr(e.X, imports)
	default:
		return false
	}
}

func isOneLineForwarder(d *ast.FuncDecl) bool {
	if d.Body == nil || len(d.Body.List) != 1 {
		return false
	}
	if d.Name.Name == "main" || d.Name.Name == "init" {
		return false
	}
	var call *ast.CallExpr
	switch stmt := d.Body.List[0].(type) {
	case *ast.ReturnStmt:
		if len(stmt.Results) != 1 {
			return false
		}
		c, ok := stmt.Results[0].(*ast.CallExpr)
		if !ok {
			return false
		}
		call = c
	case *ast.ExprStmt:
		c, ok := stmt.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		call = c
	default:
		return false
	}
	// Exclude builtin calls / type conversions.
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		if builtinIdents[fn.Name] {
			return false
		}
	case *ast.SelectorExpr:
		if id, ok := fn.X.(*ast.Ident); ok {
			switch id.Name + "." + fn.Sel.Name {
			case "fmt.Errorf", "fmt.Sprintf", "errors.New", "errors.Is", "errors.As",
				"strings.TrimSpace", "strings.EqualFold", "strings.ToLower", "strings.ToUpper":
				return false
			}
		}
	default:
		return false
	}
	// Collect parameter and receiver identifiers; a true pass-through forwarder
	// forwards parameters verbatim without constructing new logic or literals.
	params := map[string]bool{}
	if d.Type != nil && d.Type.Params != nil {
		for _, field := range d.Type.Params.List {
			for _, name := range field.Names {
				if name.Name != "_" {
					params[name.Name] = true
				}
			}
		}
	}
	recvName := ""
	if d.Recv != nil && len(d.Recv.List) > 0 && len(d.Recv.List[0].Names) > 0 {
		recvName = d.Recv.List[0].Names[0].Name
	}
	for _, arg := range call.Args {
		switch a := arg.(type) {
		case *ast.Ident:
			if !params[a.Name] && (recvName == "" || a.Name != recvName) {
				return false
			}
		case *ast.SelectorExpr:
			// Allow forwarding a receiver field (e.g., s.DB) as first arg, not arbitrary expressions.
			id, ok := a.X.(*ast.Ident)
			if !ok || recvName == "" || id.Name != recvName {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func recvTypeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return recvTypeName(e.X)
	case *ast.Ident:
		return e.Name
	case *ast.IndexExpr:
		return recvTypeName(e.X)
	case *ast.IndexListExpr:
		return recvTypeName(e.X)
	default:
		return strings.TrimSpace("recv")
	}
}
