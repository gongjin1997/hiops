package version_test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/wire"
	"hiops/internal/testkit/sampleproduct"
)

const recoveryProduct = "b16-process"

func recoveryManifest(t *testing.T, kit, ver string) version.ImportRequest {
	t.Helper()
	rel := sampleproduct.WriteManifest(t, kit, recoveryProduct+"/"+ver, map[string]any{
		"formatVersion": 2, "product": recoveryProduct, "name": "引入恢复", "version": ver,
		"artifactory": []map[string]any{
			{"id": "first", "type": "package", "path": "one", "checksum_sha256": sampleproduct.Checksum("one")},
			{"id": "second", "type": "package", "path": "two", "checksum_sha256": sampleproduct.Checksum("two")},
		},
		"services": []map[string]any{{"name": "catalog", "deployMode": "none"}},
	}, map[string]string{"one": "one", "two": "two"})
	return version.ImportRequest{ManifestRelPath: rel}
}

type importInputs struct {
	DSN, Kit, Root string
	Request        version.ImportRequest
}

// Run the real importer in a second process. The pipe only synchronizes the
// parent after the first verified copy. SIGKILL bypasses every Go defer.
func runImportChild(t *testing.T) {
	var in importInputs
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("postgres", in.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var pid int
	if err := db.QueryRow("SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	svc := version.NewService(version.Options{
		DB: db, KitRoot: in.Kit, ArtifactStoreRoot: in.Root,
		OnBeforeCopyArtifact: func(i int, _ version.ArtifactEntry) error {
			if i != 1 {
				return nil
			}
			fmt.Println("copying", pid)
			_, err := io.ReadFull(os.Stdin, make([]byte, 1))
			return err
		},
	})
	if _, err := svc.ImportManifestV2(t.Context(), in.Request, "initial-admin", "admin", "user"); err != nil {
		t.Fatal(err)
	}
}

type copyProcess struct {
	cmd    *exec.Cmd
	gate   io.WriteCloser
	output *bufio.Reader
	pid    int
}

func pauseImport(t *testing.T, in importInputs) *copyProcess {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestB16ProcessRecoveryPostgres$")
	cmd.Env = append(os.Environ(), "B16_IMPORT_CHILD=1")
	cmd.Stderr = os.Stderr
	w, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	r, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	if err = json.NewEncoder(w).Encode(in); err != nil {
		t.Fatal(err)
	}
	p := &copyProcess{cmd: cmd, gate: w, output: bufio.NewReader(r)}
	line, err := p.output.ReadString('\n')
	if _, scanErr := fmt.Sscanf(line, "copying %d", &p.pid); err != nil || scanErr != nil || p.pid <= 0 {
		rest, _ := io.ReadAll(p.output)
		t.Fatalf("child did not enter second copy: %v %s%s", err, line, rest)
	}
	return p
}

func (p *copyProcess) kill(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := p.cmd.Wait(); !errors.As(err, &exit) || exit.Exited() {
		t.Fatalf("expected signal exit, got %v", err)
	}
}

// Waiting for the OS process does not wait for PostgreSQL to see the
// disconnected socket. A live session lock must prevent recovery. Observe
// the actual owner before the fault and its release before a single cleanup.
func (p *copyProcess) ownsImportLock(t *testing.T, ctx context.Context, db *sql.DB) bool {
	t.Helper()
	var held bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_locks WHERE pid=$1 AND locktype='advisory' AND granted
	)`, p.pid).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func (p *copyProcess) waitImportUnlock(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for p.ownsImportLock(t, ctx, db) {
		select {
		case <-ctx.Done():
			t.Fatalf("importer backend %d still owns the session lock: %v", p.pid, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (p *copyProcess) resume(t *testing.T) {
	t.Helper()
	if _, err := p.gate.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
}

func checkFile(t *testing.T, name, want string) {
	t.Helper()
	if got, err := os.ReadFile(name); err != nil || string(got) != want {
		t.Fatalf("%s = %q, want %q (%v)", name, got, want, err)
	}
}

func TestB16ProcessRecoveryPostgres(t *testing.T) {
	if os.Getenv("B16_IMPORT_CHILD") == "1" {
		runImportChild(t)
		return
	}
	h := sampleproduct.NewClusterHarness(t, 0)
	root := t.TempDir()
	for _, tc := range []struct{ name, ver string }{
		{"restart", "1"}, {"retry", "2"}, {"liveAfterTTL", "3"}, {"afterRename", "4"},
		{"lostSession", "5"}, {"lostStoreLock", "6"}, {"lostAfterRename", "7"}, {"appStartup", "8"},
		{"cleanupRollback", "9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			req := recoveryManifest(t, h.KitRoot, tc.ver)
			child := pauseImport(t, importInputs{h.DSN, h.KitRoot, root, req})
			if !child.ownsImportLock(t, ctx, h.DB) {
				t.Fatalf("importer backend %d did not hold the session lock during copy", child.pid)
			}
			var id string
			if err := h.DB.QueryRowContext(ctx, `SELECT id FROM delivery_product_versions
                WHERE product=$1 AND version=$2 AND status='importing' AND created_at > now()-interval '1 minute'`, recoveryProduct, tc.ver).Scan(&id); err != nil {
				t.Fatal(err)
			}
			stage := filepath.Join(root, "versions", ".staging", id)
			target := filepath.Join(root, "versions", recoveryProduct, tc.ver)
			checkFile(t, filepath.Join(stage, "artifact-0"), "one")
			svc := version.NewService(version.Options{DB: h.DB, KitRoot: h.KitRoot, ArtifactStoreRoot: root})
			retry := func() (version.ProductVersion, error) {
				return svc.ImportManifestV2(ctx, req, "initial-admin", "admin", "user")
			}
			switch tc.name {
			case "lostSession", "lostStoreLock":
				lockFile := filepath.Join(root, "versions", ".locks", recoveryProduct+"@"+tc.ver)
				if tc.name == "lostSession" {
					var gone bool
					if err := h.DB.QueryRowContext(ctx, "SELECT pg_terminate_backend($1,5000)", child.pid).Scan(&gone); err != nil || !gone {
						t.Fatalf("terminate isolated importing session: %t %v", gone, err)
					}
				} else if err := os.Rename(lockFile, lockFile+".moved"); err != nil {
					t.Fatal(err)
				}
				// Each guard must work on its own. The importer must fail before
				// publishing if either the session or the lock inode was lost.
				if n, err := svc.CleanupStaleImports(ctx); err != nil || n != 0 {
					t.Fatalf("stole live import: %d %v", n, err)
				}
				if _, err := retry(); err == nil || !strings.Contains(err.Error(), "正在引入") {
					t.Fatalf("concurrent retry: %v", err)
				}
				checkFile(t, filepath.Join(stage, "artifact-0"), "one")
				child.resume(t)
				output, _ := io.ReadAll(child.output)
				var exit *exec.ExitError
				if err := child.cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), "--- FAIL: TestB16ProcessRecoveryPostgres") {
					t.Fatalf("lost owner unexpectedly completed or hung: %v %s", err, output)
				}
				if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("lost owner published: %v", err)
				}
			case "liveAfterTTL":
				if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_product_versions SET created_at=now()-interval '2 hours' WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
				if n, err := svc.CleanupStaleImports(ctx); err != nil || n != 0 {
					t.Fatalf("startup removed live owner: cleaned=%d err=%v", n, err)
				}
				if _, err := retry(); err == nil || !strings.Contains(err.Error(), "正在引入") {
					t.Fatalf("concurrent import: %v", err)
				}
				other := version.NewService(version.Options{DB: h.DB, KitRoot: h.KitRoot, ArtifactStoreRoot: t.TempDir()})
				if n, err := other.CleanupStaleImports(ctx); err != nil || n != 0 {
					t.Fatalf("cleanup from a different root: %d %v", n, err)
				}
				if _, err := other.ImportManifestV2(ctx, req, "initial-admin", "admin", "user"); err == nil || !strings.Contains(err.Error(), "正在引入") {
					t.Fatalf("different root: %v", err)
				}
				checkFile(t, filepath.Join(stage, "artifact-0"), "one")
				child.resume(t)
				output, _ := io.ReadAll(child.output)
				if err := child.cmd.Wait(); err != nil {
					t.Fatalf("live import: %s (%v)", output, err)
				}
			case "afterRename", "lostAfterRename":
				// Block a real phase-two INSERT after rename, before ready.
				tx, err := h.DB.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if _, err = tx.ExecContext(ctx, "LOCK TABLE delivery_version_services IN ACCESS EXCLUSIVE MODE"); err != nil {
					t.Fatal(err)
				}
				child.resume(t)
				for {
					if _, err = os.Stat(filepath.Join(target, "artifact-1")); err == nil {
						break
					}
					select {
					case <-ctx.Done():
						t.Fatal("rename not reached")
					case <-time.After(10 * time.Millisecond):
					}
				}
				if n, err := svc.CleanupStaleImports(ctx); err != nil || n != 0 {
					t.Fatalf("cleanup while publishing: %d %v", n, err)
				}
				if tc.name == "afterRename" {
					child.kill(t)
				} else if err = os.Remove(filepath.Join(root, "versions", ".locks", recoveryProduct+"@"+tc.ver)); err != nil {
					t.Fatal(err)
				}
				if err = tx.Rollback(); err != nil {
					t.Fatal(err)
				}
				if tc.name == "lostAfterRename" {
					output, _ := io.ReadAll(child.output)
					if err := child.cmd.Wait(); err == nil || !strings.Contains(string(output), "--- FAIL: TestB16ProcessRecoveryPostgres") {
						t.Fatalf("published with lost lock: %v %s", err, output)
					}
				}
			default:
				child.kill(t)
			}
			// A killed backend blocked on the second-phase INSERT can only
			// finish disconnecting after the table lock above is released.
			child.waitImportUnlock(t, ctx, h.DB)
			if tc.name == "cleanupRollback" {
				// Fail the actual DELETE after the filesystem cleanup. The next
				// attempt must still recognize the fresh row without its directory.
				if _, err := h.DB.ExecContext(ctx, `CREATE FUNCTION interrupt_cleanup() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'B16 interrupt cleanup'; END $$;
CREATE TRIGGER b16_interrupt BEFORE DELETE ON delivery_product_versions
FOR EACH ROW EXECUTE FUNCTION interrupt_cleanup()`); err != nil {
					t.Fatal(err)
				}
				if n, err := svc.CleanupStaleImports(ctx); n != 0 || err == nil || !strings.Contains(err.Error(), "B16 interrupt cleanup") {
					t.Fatalf("cleanup did not roll back: %d %v", n, err)
				}
				if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("cleanup did not remove stage: %v", err)
				}
				if _, err := h.DB.ExecContext(ctx, "DROP TRIGGER b16_interrupt ON delivery_product_versions"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "restart" {
				if n, err := svc.CleanupStaleImports(ctx); err != nil || n != 1 {
					t.Fatalf("startup after SIGKILL: cleaned=%d want=1 err=%v", n, err)
				}
			}
			if tc.name == "appStartup" {
				srv, err := app.New(ctx, h.DB, app.Options{
					AdminPassword: h.AdminPass, DSN: h.DSN, SoftwarePackageRoot: root, SoftwareStageDir: t.TempDir(),
					Delivery: wire.Options{VersionSourceDir: h.KitRoot, CredentialKey: strings.Repeat("7c", 32)},
				})
				if err != nil {
					t.Fatal(err)
				}
				defer srv.Envs.Close()
				var exists bool
				if err = h.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM delivery_product_versions WHERE id=$1)", id).Scan(&exists); err != nil || exists {
					t.Fatalf("app.New did not recover reservation: exists=%t err=%v", exists, err)
				}
				svc = srv.Versions
			}
			if tc.name != "liveAfterTTL" {
				pv, err := retry()
				if err != nil {
					t.Fatalf("immediate retry after interrupted import: %v", err)
				}
				if pv.ID == id || (tc.name != "restart" && tc.name != "appStartup" && !strings.Contains(pv.Notice, "上次引入未完成，已清理")) {
					t.Fatalf("retry id=%s old=%s notice=%q", pv.ID, id, pv.Notice)
				}
				id = pv.ID
			}
			if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staging remains: %v", err)
			}
			if n, err := svc.CleanupStaleImports(ctx); err != nil || n != 0 {
				t.Fatalf("cleanup after ready: %d %v", n, err)
			}
			if _, err := retry(); err == nil || !strings.Contains(err.Error(), "禁止覆盖") {
				t.Fatalf("immutable version: %v", err)
			}
			var count int
			if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions v JOIN delivery_version_artifacts a ON v.id=a.version_id
                WHERE v.id=$1 AND status='ready'`, id).Scan(&count); err != nil || count != 2 {
				t.Fatalf("ready artifacts: count=%d err=%v", count, err)
			}
			checkFile(t, filepath.Join(target, "artifact-0"), "one")
			checkFile(t, filepath.Join(target, "artifact-1"), "two")
		})
	}
}
