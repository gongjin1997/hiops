package previous_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestOnlyCLISubcommandImportsPreviousMigrationPackage enforces P4-14's isolation invariant:
// "除 cmd/hiops 的子命令入口外，没有其他包引用 internal/migrate/previous".
func TestOnlyCLISubcommandImportsPreviousMigrationPackage(t *testing.T) {
	repoRoot := filepath.Join("..", "..", "..", "..")
	fset := token.NewFileSet()
	var violations []string

	for _, top := range []string{"cmd", "internal"} {
		root := filepath.Join(repoRoot, top)
		err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				rel, _ := filepath.Rel(repoRoot, p)
				relSlash := filepath.ToSlash(rel)
				if strings.HasPrefix(relSlash, "internal/migrate/previous") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			rel, err := filepath.Rel(repoRoot, p)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			file, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range file.Imports {
				val, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					continue
				}
				if val == "hiops/internal/migrate/previous" || strings.HasPrefix(val, "hiops/internal/migrate/previous/") {
					if relSlash != "cmd/hiops/cli/run.go" && !strings.HasPrefix(relSlash, "cmd/hiops/cli/test/") {
						violations = append(violations, relSlash+" imports "+val)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", top, err)
		}
	}
	if len(violations) > 0 {
		t.Fatalf("forbidden imports of internal/migrate/previous:\n%s", strings.Join(violations, "\n"))
	}
}
