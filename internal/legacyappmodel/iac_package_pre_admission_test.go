package legacyappmodel

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const iacRecoveryContents = "registered test archive"

func iacRecoverySpec(job string) iacPreAdmissionIntentRecord {
	sum := sha256.Sum256([]byte(iacRecoveryContents))
	return iacPreAdmissionIntentRecord{job, "job-" + job + "-archive", hex.EncodeToString(sum[:])}
}

func TestIACPreAdmissionRecoveryChild(t *testing.T) {
	switch os.Getenv("LIVEOPS_IAC_STAGE_SCENARIO") {
	case "part", "published", "collision":
	default:
		return
	}
	root, err := os.OpenRoot(os.Getenv("LIVEOPS_IAC_STAGE_ROOT"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	mode := os.Getenv("LIVEOPS_IAC_STAGE_SCENARIO")
	record := iacRecoverySpec(mode)
	stage, err := beginIACStage(root, "env", "app", record, false)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.stages.Close()
	defer stage.close()
	if mode == "part" {
		spec := saltPackageRegistration{DirectURL: os.Getenv("LIVEOPS_IAC_STAGE_SERVER"), SHA256: record.SHA}
		go func() {
			for {
				dir, err := stage.work.Open(".")
				if err != nil {
					return
				}
				items, _ := dir.ReadDir(-1)
				dir.Close()
				for _, item := range items {
					if item.Name() == iacPreAdmissionIntent {
						continue
					}
					if f, err := item.Info(); err == nil && f.Size() > 0 {
						fmt.Println("ready")
						return
					}
				}
				time.Sleep(time.Millisecond)
			}
		}()
		_ = fetchIACPackage(t.Context(), stage.work, iacPreAdmissionAnchor, spec, http.DefaultTransport, iacDirectPackageLimit)
		t.Fatal("partial download finished before process kill")
	}
	if err := stage.work.WriteFile(iacPreAdmissionAnchor, []byte(iacRecoveryContents), 0600); err != nil {
		t.Fatal(err)
	}
	err = stage.publish()
	if mode == "collision" {
		if !errors.Is(err, os.ErrExist) {
			t.Fatal(err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	fmt.Println("ready")
	time.Sleep(time.Minute)
}

func TestIACPreAdmissionRecoversAfterProcessKill(t *testing.T) {
	for _, test := range []struct {
		mode                     string
		committed, keep, replace bool
	}{
		{"part", false, false, false},
		{"published", false, false, false},
		{"published", true, true, false},
		{"collision", false, true, false},
		{"published", false, true, true},
	} {
		t.Run(fmt.Sprintf("%s-owned=%t-replaced=%t", test.mode, test.committed, test.replace), func(t *testing.T) {
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			record := iacRecoverySpec(test.mode)
			if test.mode == "collision" {
				if err := root.WriteFile(record.Target, []byte(iacRecoveryContents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, "partial")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer server.Close()
			child := exec.Command(os.Args[0], "-test.run=^TestIACPreAdmissionRecoveryChild$")
			child.Env = append(os.Environ(), "LIVEOPS_IAC_STAGE_SCENARIO="+test.mode, "LIVEOPS_IAC_STAGE_ROOT="+dir, "LIVEOPS_IAC_STAGE_SERVER="+server.URL+"/artifact")
			stdout, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			child.Stderr = os.Stderr
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
			ready := make(chan string, 1)
			go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); ready <- line }()
			select {
			case line := <-ready:
				if line != "ready\n" {
					t.Fatalf("child did not stage: %q", line)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("timed out waiting for child file state")
			}
			var lookups int
			accepted := func(context.Context, string) (bool, error) { lookups++; return test.committed, nil }
			if err := sweepIACStageRoot(t.Context(), root, "env", "app", false, accepted); err != nil {
				t.Fatal(err)
			}
			if lookups != 0 {
				t.Fatal("active download or publication was reclaimed")
			}
			if err := child.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := child.Wait(); err == nil {
				t.Fatal("expected killed worker")
			}
			if test.replace {
				if err := root.Remove(record.Target); err != nil {
					t.Fatal(err)
				}
				if err := root.WriteFile(record.Target, []byte(iacRecoveryContents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := sweepIACStageRoot(t.Context(), root, "other", "app", false, accepted); err != nil || lookups != 0 {
				t.Fatalf("different environment inspected the workspace: %d %v", lookups, err)
			}
			for i := 0; i < 2; i++ {
				if err := sweepIACStageRoot(t.Context(), root, "env", "app", false, accepted); err != nil {
					t.Fatal(err)
				}
			}
			if lookups != 1 {
				t.Fatalf("expected one orphan lookup, got %d", lookups)
			}
			if _, err := root.Stat(record.Target); (err == nil) != test.keep {
				t.Fatalf("target presence differs: %v", err)
			}
			entries, err := os.ReadDir(filepath.Join(dir, iacPreAdmissionDir))
			if err != nil || len(entries) != 0 {
				t.Fatalf("evidence remains: %v %v", entries, err)
			}
		})
	}
}

func TestIACPreAdmissionWaitsForAdmissionTransaction(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed-%t", commit), func(t *testing.T) {
			s := service{db: modelDB(t)}
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			record := iacRecoverySpec(uuid())
			stage, err := beginIACStage(root, "env", "app", record, false)
			if err != nil {
				t.Fatal(err)
			}
			err = stage.work.WriteFile(iacPreAdmissionAnchor, []byte(iacRecoveryContents), 0600)
			if err == nil {
				err = stage.publish()
			}
			stage.close()
			stage.stages.Close()
			if err != nil {
				t.Fatal(err)
			}
			tx, err := s.lockWrites(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := saveDocument(t.Context(), tx, iacJobFamily, record.Job, document{"id": record.Job, "appId": "app"}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			started := make(chan struct{})
			go func() {
				done <- sweepIACStageRoot(ctx, root, "env", "app", false, func(ctx context.Context, job string) (bool, error) {
					close(started)
					return s.iacPackageAccepted(ctx, job)
				})
			}()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("sweep did not inspect the job: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			select {
			case err := <-done:
				t.Fatalf("sweep returned before admission resolved: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			if _, err := root.Stat(record.Target); err != nil {
				t.Fatal(err)
			}
			if commit {
				err = tx.Commit()
			} else {
				err = tx.Rollback()
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			_, statErr := root.Stat(record.Target)
			if commit && statErr != nil || !commit && !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("unexpected target status: %v", statErr)
			}
		})
	}
}

func TestIACPreAdmissionProtectsDirectoryInitialization(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir(iacPreAdmissionDir, 0700); err != nil {
		t.Fatal(err)
	}
	stages, err := openIACStageDirectory(root, iacPreAdmissionDir)
	if err != nil {
		t.Fatal(err)
	}
	defer stages.Close()
	job := iacStagePrefix("env", "app") + uuid()
	setup, err := iacStageLock(stages, false)
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if err := stages.Mkdir(job, 0700); err != nil {
		t.Fatal(err)
	}
	draft := filepath.Join(job, iacPreAdmissionDraft)
	if err := stages.WriteFile(draft, []byte(`{"incomplete"`), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(context.Context, string) (bool, error) {
		return false, errors.New("initialization draft should not query a job")
	}
	if err := sweepIACStageRoot(t.Context(), root, "env", "app", false, check); err != nil {
		t.Fatal(err)
	}
	if _, err := stages.Stat(draft); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(setup.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := sweepIACStageRoot(t.Context(), root, "env", "app", false, check); err != nil {
		t.Fatal(err)
	}
	if _, err := stages.Stat(job); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("abandoned initialization persists: %v", err)
	}
}
