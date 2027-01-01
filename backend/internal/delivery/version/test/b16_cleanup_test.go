package version_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/testkit/sampleproduct"
)

func importMarker(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var scope string
	if err := db.QueryRowContext(t.Context(), `SELECT oid::text || '_' || 'delivery_product_versions'::regclass::oid::text
FROM pg_database WHERE datname=current_database()`).Scan(&scope); err != nil {
		t.Fatal(err)
	}
	return ".hiops_import_" + scope + "_" + id
}

func markInterrupted(t *testing.T, db *sql.DB, dir, id string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, importMarker(t, db, id)), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedImport(t *testing.T, db *sql.DB, id, ver string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), `INSERT INTO delivery_product_versions
        (id,product,version,manifest_sha256,status)
        VALUES ($1,$2,$3,'placeholder','importing')`, id, recoveryProduct, ver); err != nil {
		t.Fatal(err)
	}
}

func makeStoredFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestB16SharedStorePostgres(t *testing.T) {
	ctx := t.Context()
	a := sampleproduct.NewClusterHarness(t, 0)
	b := sampleproduct.NewClusterHarness(t, 0)
	root := t.TempDir()
	req := recoveryManifest(t, a.KitRoot, "shared")
	child := pauseImport(t, importInputs{a.DSN, a.KitRoot, root, req})
	svc := version.NewService(version.Options{DB: b.DB, KitRoot: a.KitRoot, ArtifactStoreRoot: root})
	// Independent platform schemas must coordinate on the physical target.
	if _, err := svc.ImportManifestV2(ctx, req, "initial-admin", "admin", "user"); err == nil || !strings.Contains(err.Error(), "正在引入") {
		t.Fatalf("other platform took the store: %v", err)
	}
	seedImport(t, b.DB, "other-import", "shared")
	if n, err := svc.CleanupStaleImports(ctx); err != nil || n != 0 {
		t.Fatalf("other platform cleaned active owner: %d %v", n, err)
	}
	child.resume(t)
	output, _ := io.ReadAll(child.output)
	if err := child.cmd.Wait(); err != nil {
		t.Fatalf("original import: %v %s", err, output)
	}
	ready := filepath.Join(root, "versions", recoveryProduct, "shared", "artifact-0")
	checkFile(t, ready, "one")
	if n, err := svc.CleanupStaleImports(ctx); err == nil || n != 0 {
		t.Fatalf("expected refusal to clean foreign target: %d %v", n, err)
	}
	if _, err := svc.ImportManifestV2(ctx, req, "initial-admin", "admin", "user"); err == nil {
		t.Fatal("replaced another platform's ready target")
	}
	// A restored pre-commit snapshot may even contain the same row ID.
	var readyID string
	if err := a.DB.QueryRowContext(ctx, "SELECT id FROM delivery_product_versions WHERE product=$1 AND status='ready'", recoveryProduct).Scan(&readyID); err != nil {
		t.Fatal(err)
	}
	if _, err := b.DB.ExecContext(ctx, "UPDATE delivery_product_versions SET id=$1 WHERE id='other-import'", readyID); err != nil {
		t.Fatal(err)
	}
	// Also simulate a crash immediately after COMMIT, before marker removal.
	markInterrupted(t, a.DB, filepath.Dir(ready), readyID)
	if n, err := svc.CleanupStaleImports(ctx); err == nil || n != 0 {
		t.Fatalf("stale snapshot removed ready files: %d %v", n, err)
	}
	checkFile(t, ready, "one")
	var count int
	if err := a.DB.QueryRowContext(ctx, "SELECT count(*) FROM delivery_product_versions WHERE status='ready' AND product=$1", recoveryProduct).Scan(&count); err != nil || count != 1 {
		t.Fatalf("ready rows=%d err=%v", count, err)
	}
}

func TestB16ImportHTTPRecoveryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	root := h.Server.Versions.ArtifactStoreRoot
	req := recoveryManifest(t, h.KitRoot, "http")
	child := pauseImport(t, importInputs{h.DSN, h.KitRoot, root, req})
	const endpoint = "/api/v1/system/product-versions/import"
	var rejected struct {
		Error struct{ Code, Message string }
	}
	h.API(http.MethodPost, endpoint, req, http.StatusUnprocessableEntity, &rejected)
	if rejected.Error.Code != "VALIDATION_FAILED" || !strings.Contains(rejected.Error.Message, "正在引入") {
		t.Fatalf("active import response: %+v", rejected)
	}
	child.kill(t)
	var pv version.ProductVersion
	h.API(http.MethodPost, endpoint, req, http.StatusCreated, &pv)
	if pv.ID == "" || pv.Notice != "上次引入未完成，已清理" {
		t.Fatalf("retry id=%q notice=%q", pv.ID, pv.Notice)
	}
	h.API(http.MethodPost, endpoint, req, http.StatusUnprocessableEntity, &rejected)
	if rejected.Error.Code != "VALIDATION_FAILED" || !strings.Contains(rejected.Error.Message, "禁止覆盖") {
		t.Fatalf("ready version response: %+v", rejected)
	}
	checkFile(t, filepath.Join(root, "versions", recoveryProduct, "http", "artifact-0"), "one")
}

// 无法证明目录归属时，保留文件并立即报告实际冲突。
func TestB16N01ImportErrorsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.Versions
	root := filepath.Join(svc.ArtifactStoreRoot, "versions")
	reject := func(ver, want string) {
		t.Helper()
		req := recoveryManifest(t, h.KitRoot, ver)
		var result struct {
			Error struct{ Code, Message string }
		}
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", req, http.StatusUnprocessableEntity, &result)
		t.Logf("%s HTTP 422 %s %s", ver, result.Error.Code, result.Error.Message)
		if result.Error.Code != "VALIDATION_FAILED" || result.Error.Message != want {
			t.Errorf("%s: expected VALIDATION_FAILED and %q, got %+v", ver, want, result.Error)
		}
	}
	for _, tc := range []struct{ ver, want string }{
		{"old-stage", "无法确认版本暂存目录的归属，已保留现场，请管理员核实后再试。"},
		{"old-target", "无法确认版本目标目录的归属，已保留现场，请管理员核实后再试。"},
	} {
		id := "v173-" + tc.ver
		seedImport(t, h.DB, id, tc.ver)
		dir := filepath.Join(root, ".staging", id)
		if tc.ver == "old-target" {
			dir = filepath.Join(root, recoveryProduct, tc.ver)
		}
		first, partial := filepath.Join(dir, "artifact-0"), filepath.Join(dir, "artifact-1")
		makeStoredFile(t, first)
		makeStoredFile(t, partial)
		if n, err := svc.CleanupStaleImports(t.Context()); n != 0 || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s startup: cleaned=%d error=%v", tc.ver, n, err)
		}
		reject(tc.ver, tc.want)
		checkFile(t, first, "keep")
		checkFile(t, partial, "keep")
		var status string
		if err := h.DB.QueryRowContext(t.Context(), "SELECT status FROM delivery_product_versions WHERE id=$1", id).Scan(&status); err != nil || status != "importing" {
			t.Fatalf("%s: status=%q err=%v", tc.ver, status, err)
		}
	}
	svc.OnBeforeCopyArtifact = func(i int, _ version.ArtifactEntry) error {
		if i == 1 {
			lock := filepath.Join(root, ".locks", recoveryProduct+"@lost")
			return os.Rename(lock, lock+".moved")
		}
		return nil
	}
	reject("lost", "版本引入已失去制品库锁")
	if _, err := os.Stat(filepath.Join(root, recoveryProduct, "lost")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published without lock: %v", err)
	}
}

func TestB16ArtifactIDIsAFileNamePrefix(t *testing.T) {
	raw := []byte(`{"formatVersion":2,"product":"b16","version":"1","artifactory":[{"id":"a/b","path":"one","checksum_sha256":"` + sampleproduct.Checksum("one") + `"}],"services":[{"name":"catalog","deployMode":"none"}]}`)
	if _, _, _, err := version.ParseAndValidateManifestV2(raw, nil, false); err == nil || !strings.Contains(err.Error(), "id") {
		t.Fatalf("invalid artifact id: %v", err)
	}
}

func TestB16CleanupScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	root := t.TempDir()
	svc := version.NewService(version.Options{DB: h.DB, KitRoot: h.KitRoot, ArtifactStoreRoot: root})
	target := func(ver string) string { return filepath.Join(root, "versions", recoveryProduct, ver) }
	stage := func(id string) string { return filepath.Join(root, "versions", ".staging", id) }
	// No ownership proof, including a nonempty, unmarked staging directory.
	seedImport(t, h.DB, "foreign-target", "unmarked")
	seedImport(t, h.DB, "foreign-stage", "unknown")
	seedImport(t, h.DB, "symlink", "link")
	seedImport(t, h.DB, "platform-only", "platform")
	if _, err := h.DB.Exec(`UPDATE delivery_product_versions SET created_at=now()-interval '3 hours' WHERE id='platform-only'`); err != nil {
		t.Fatal(err)
	}
	seedImport(t, h.DB, "owned-reservation", "unused")
	markInterrupted(t, h.DB, stage("owned-reservation"), "owned-reservation")
	outside := t.TempDir()
	for _, path := range []string{target("unmarked"), stage("foreign-stage"), outside} {
		makeStoredFile(t, filepath.Join(path, "evidence"))
	}
	if err := os.Symlink(outside, target("link")); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.CleanupStaleImports(ctx); err == nil || n != 1 {
		t.Fatalf("expected one owned reservation cleared and directory conflicts reported, got %d %v", n, err)
	}
	for _, path := range []string{target("unmarked"), stage("foreign-stage"), target("link")} {
		checkFile(t, filepath.Join(path, "evidence"), "keep")
	}
	if _, err := svc.ImportManifestV2(ctx, recoveryManifest(t, h.KitRoot, "platform"), "initial-admin", "admin", "user"); err == nil || !strings.Contains(err.Error(), "无法确认版本引入记录的归属") {
		t.Fatalf("unclaimed reservation: %v", err)
	}
	var count int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions WHERE id IN
        ('foreign-target','foreign-stage','symlink','platform-only') AND status='importing'`).Scan(&count); err != nil || count != 4 {
		t.Fatalf("unresolved rows=%d err=%v", count, err)
	}
}

// Hold the candidate row in another real session. pg_blocking_pids proves
// cleanup has already scanned the candidate and is waiting to revalidate it.
func TestB16CleanupRacePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, ver := range []string{"ready", "replaced", "retry"} {
		t.Run(ver, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			root := t.TempDir()
			svc := version.NewService(version.Options{DB: h.DB, KitRoot: h.KitRoot, ArtifactStoreRoot: root})
			req := recoveryManifest(t, h.KitRoot, ver)
			id := "old-" + ver
			seedImport(t, h.DB, id, ver)
			dir := filepath.Join(root, "versions", recoveryProduct, ver)
			markInterrupted(t, h.DB, dir, id)
			file := filepath.Join(dir, "evidence")
			makeStoredFile(t, file)
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			var pid int
			if err = tx.QueryRowContext(ctx, "SELECT pg_backend_pid() FROM delivery_product_versions WHERE id=$1 FOR UPDATE", id).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			type result struct {
				n   int
				err error
			}
			done := make(chan result, 1)
			go func() { n, err := svc.CleanupStaleImports(ctx); done <- result{n, err} }()
			for {
				var blocked bool
				if err = h.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case r := <-done:
					t.Fatalf("cleanup returned before row unlock: %+v", r)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(10 * time.Millisecond):
				}
			}
			retry := func() (version.ProductVersion, error) {
				return svc.ImportManifestV2(ctx, req, "initial-admin", "admin", "user")
			}
			if _, err := retry(); err == nil || !strings.Contains(err.Error(), "正在引入") {
				t.Fatalf("retry raced cleanup: %v", err)
			}
			checkFile(t, file, "keep")
			want := 0
			switch ver {
			case "ready":
				_, err = tx.ExecContext(ctx, "UPDATE delivery_product_versions SET status='ready' WHERE id=$1", id)
			case "replaced":
				_, err = tx.ExecContext(ctx, "UPDATE delivery_product_versions SET id='next-generation',created_at=now() WHERE id=$1", id)
			case "retry":
				want = 1
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			r := <-done
			if r.err != nil || r.n != want {
				t.Fatalf("cleanup got %+v want=%d", r, want)
			}
			if want == 0 {
				checkFile(t, file, "keep")
				return
			}
			if _, err = os.Stat(file); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("old target remains: %v", err)
			}
			if _, err = retry(); err != nil {
				t.Fatal(err)
			}
			if n, err := svc.CleanupStaleImports(ctx); err != nil || n != 0 {
				t.Fatalf("recovery repeated: %d %v", n, err)
			}
			checkFile(t, filepath.Join(dir, "artifact-0"), "one")
		})
	}
}
