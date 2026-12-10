package store_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/store"
)

// TestNoLegacyDBIdentifiersInRuntimeCode enforces that legacy table/column/schema
// constants defined in internal/store/legacy_tables.go are never referenced by
// active runtime functions after P4-12 (only frozen historical migration DDLs,
// rename migrations, one-time previous-version upgrade package, and explicit
// Migrate*Tx upgrade helpers may reference them).
func TestNoLegacyDBIdentifiersInRuntimeCode(t *testing.T) {
	if store.EnvSchemaPrefix != "env_" {
		t.Fatalf("expected canonical EnvSchemaPrefix=env_, got %q", store.EnvSchemaPrefix)
	}

	repoRoot := filepath.Join("..", "..", "..")
	guardedIdents := map[string]bool{
		"LegacyTablePrefix":            true,
		"LegacyEnvSchemaPrefix":        true,
		"LegacyTableObjectStoreConfig": true,
		"LegacyColSourceStore":         true,
		"LegacyColTargetStore":         true,
		"LegacyColStoreRule":           true,
		"LegacyColRegistryRule":        true,
		"LegacyColStorePath":           true,
	}
	exemptFiles := map[string]bool{
		"internal/store/legacy_tables.go":     true,
		"internal/store/rename_migrations.go": true,
		"internal/app/migrations.go":          true,
	}
	exemptFuncs := map[string]bool{
		"internal/iam/token/tokens.go:MigrateConfigClientKeysToServiceAccountsTx":  true,
		"internal/delivery/artifact/unified_rules.go:MigrateLegacyArtifactRulesTx": true,
		"internal/software/unified_artifacts.go:MigrateLegacyArtifactsTx":          true,
	}

	var violations []string
	fset := token.NewFileSet()

	for _, topDir := range []string{"internal", "cmd"} {
		rootDir := filepath.Join(repoRoot, topDir)
		err := filepath.WalkDir(rootDir, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				rel, _ := filepath.Rel(repoRoot, path)
				relSlash := filepath.ToSlash(rel)
				if strings.HasPrefix(relSlash, "internal/migrate/previous") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			if exemptFiles[relSlash] {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				funcKey := relSlash + ":" + fn.Name.Name
				if exemptFuncs[funcKey] {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.SelectorExpr:
						if guardedIdents[x.Sel.Name] {
							pos := fset.Position(x.Pos())
							violations = append(violations, relSlash+":"+fn.Name.Name+" line "+itoa(pos.Line)+" references "+x.Sel.Name)
						}
					case *ast.Ident:
						if guardedIdents[x.Name] {
							pos := fset.Position(x.Pos())
							violations = append(violations, relSlash+":"+fn.Name.Name+" line "+itoa(pos.Line)+" references "+x.Name)
						}
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", topDir, err)
		}
	}

	if len(violations) > 0 {
		t.Fatalf("runtime functions must not reference legacy DB table/column/schema constants after P4-12:\n%s", strings.Join(violations, "\n"))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
