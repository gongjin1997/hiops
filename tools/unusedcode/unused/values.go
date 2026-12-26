package unused

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

// sameOnPurpose are parameters that get one fixed value today and still stay.
var sameOnPurpose = map[string]string{
	"objectstore.ObjectStore.ListDirectory(bucket)": "每个对象存储方法都带桶名，空值是默认桶",
	"objectstore.ObjectStore.PutStream(bucket)":     "每个对象存储方法都带桶名，空值是默认桶",
	"openapi.ValidateDomainWriteContracts(match)":   "测试按业务范围筛选接口",
}

// function is what the calls of one function show.
type function struct {
	name, at string
	params   []string
	args     []map[string]bool
	calls    int
	// asValue: the function is also passed around, so its signature is not its own.
	asValue bool
}

// Values lists package-level constants and variables that nothing refers to,
// and parameters that get the same true, false, nil or "" at every call.
// pkgs are the packages without their tests, testkit left out.
func Values(pkgs []*packages.Package) []string {
	names := map[string]string{} // constant or variable -> where it is declared
	used := map[string]bool{}
	funcs := map[string]*function{}
	contract := map[string]bool{} // method names some interface asks for
	for _, pkg := range pkgs {
		for id, obj := range pkg.TypesInfo.Defs {
			switch obj := obj.(type) {
			case *types.Const, *types.Var:
				if key := topLevel(obj); key != "" && id.Name != "_" {
					names[key] = position(pkg.Fset, id.Pos())
				}
			case *types.Func:
				f := called(funcs, obj)
				f.at = position(pkg.Fset, id.Pos())
				if recv := receiver(obj); recv != nil && types.IsInterface(recv) {
					contract[obj.Name()] = true
				}
			}
		}
		for _, file := range pkg.Syntax {
			calls(pkg.TypesInfo, file, funcs)
		}
		for _, obj := range pkg.TypesInfo.Uses {
			if key := topLevel(obj); key != "" {
				used[key] = true
			}
		}
	}
	var out []string
	for key, at := range names {
		if !used[key] {
			out = append(out, fmt.Sprintf("%s 没有程序用到 %s", at, key[strings.LastIndex(key, "/")+1:]))
		}
	}
	for _, f := range funcs {
		method := f.name[strings.LastIndex(f.name, ".")+1:]
		if f.at == "" || f.calls == 0 || f.asValue || contract[method] || strings.HasSuffix(method, "ForTest") {
			continue
		}
		for i, seen := range f.args {
			label := fmt.Sprintf("%s(%s)", f.name, f.params[i])
			if _, stays := sameOnPurpose[label]; stays || len(seen) != 1 || seen[""] {
				continue
			}
			for value := range seen {
				out = append(out, fmt.Sprintf("%s %s 每次调用都传 %s：去掉参数和走不到的分支", f.at, label, value))
			}
		}
	}
	slices.Sort(out)
	return out
}

// calls notes what file passes to each function.
func calls(info *types.Info, file *ast.File, funcs map[string]*function) {
	callee := map[*ast.Ident]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fun := ast.Unparen(call.Fun)
		switch generic := fun.(type) {
		case *ast.IndexExpr:
			fun = generic.X
		case *ast.IndexListExpr:
			fun = generic.X
		}
		id, _ := fun.(*ast.Ident)
		if sel, ok := fun.(*ast.SelectorExpr); ok {
			id = sel.Sel
		}
		if id == nil {
			return true
		}
		obj, ok := info.Uses[id].(*types.Func)
		if !ok {
			return true
		}
		callee[id] = true
		f := called(funcs, obj)
		f.calls++
		variadic := obj.Signature().Variadic()
		for i := range f.args {
			value := ""
			if len(call.Args) >= len(f.args) && !(variadic && i == len(f.args)-1) {
				value = fixed(info, call.Args[i])
			}
			f.args[i][value] = true
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && !callee[id] {
			if obj, ok := info.Uses[id].(*types.Func); ok {
				called(funcs, obj).asValue = true
			}
		}
		return true
	})
}

// fixed is the argument when it is true, false, nil or "", and empty otherwise.
func fixed(info *types.Info, arg ast.Expr) string {
	value := info.Types[arg]
	if value.IsNil() {
		return "nil"
	}
	if value.Value == nil {
		return ""
	}
	if text := value.Value.ExactString(); slices.Contains([]string{"true", "false", `""`}, text) {
		return text
	}
	return ""
}

func called(funcs map[string]*function, obj *types.Func) *function {
	obj = obj.Origin()
	key := obj.FullName()
	if funcs[key] == nil {
		name := obj.Name()
		if named := receiver(obj); named != nil {
			name = types.TypeString(named, func(*types.Package) string { return "" }) + "." + name
		}
		if obj.Pkg() != nil {
			name = obj.Pkg().Name() + "." + name
		}
		f := &function{name: name}
		for param := range obj.Signature().Params().Variables() {
			f.params = append(f.params, param.Name())
			f.args = append(f.args, map[string]bool{})
		}
		funcs[key] = f
	}
	return funcs[key]
}

// receiver is the type a method belongs to, without the pointer.
func receiver(obj *types.Func) types.Type {
	recv := obj.Signature().Recv()
	if recv == nil {
		return nil
	}
	if ptr, ok := recv.Type().(*types.Pointer); ok {
		return ptr.Elem()
	}
	return recv.Type()
}

// topLevel names a constant or variable declared outside any function.
func topLevel(obj types.Object) string {
	switch obj.(type) {
	case *types.Const, *types.Var:
		if pkg := obj.Pkg(); pkg != nil && obj.Parent() == pkg.Scope() {
			return pkg.Path() + "." + obj.Name()
		}
	}
	return ""
}

func position(fset *token.FileSet, pos token.Pos) string {
	at := fset.Position(pos)
	if dir, err := filepath.Abs("."); err == nil {
		if rel, err := filepath.Rel(dir, at.Filename); err == nil {
			at.Filename = rel
		}
	}
	return fmt.Sprintf("%s:%d", at.Filename, at.Line)
}

// load type-checks the module without its tests and without testkit.
func load() ([]*packages.Package, error) {
	found, err := packages.Load(&packages.Config{Mode: packages.LoadSyntax}, append([]string{"./internal/..."}, programs...)...)
	if err != nil {
		return nil, err
	}
	var out []*packages.Package
	for _, pkg := range found {
		if len(pkg.Errors) > 0 {
			return nil, pkg.Errors[0]
		}
		if !testkit(pkg.PkgPath) {
			out = append(out, pkg)
		}
	}
	return out, nil
}
