package legacyappmodel

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const iacRecoveryScript = "#!/bin/sh\nprintf stage-recovery\n"

func TestIACScriptPreAdmissionChild(t *testing.T) {
	mode := os.Getenv("LIVEOPS_IAC_SCRIPT_STAGE_MODE")
	if mode == "" {
		return
	}
	path, subID := os.Getenv("LIVEOPS_IAC_SCRIPT_STAGE_ROOT"), os.Getenv("LIVEOPS_IAC_SCRIPT_STAGE_SUB")
	dsn, err := url.Parse(os.Getenv("LIVEOPS_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	q := dsn.Query()
	q.Set("search_path", os.Getenv("LIVEOPS_IAC_SCRIPT_STAGE_SCHEMA"))
	dsn.RawQuery = q.Encode()
	db, err := sql.Open("postgres", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	s := service{db: db}
	tx, err := s.lockWrites(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	record := iacPreAdmissionIntentRecord{subID, "liveops-" + subID + ".sh", iacScriptDigest(iacRecoveryScript)}
	stage, err := beginIACStageKind(root, "additional", "owner", record, iacStageJobScript)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.stages.Close()
	defer stage.close()
	identity, err := publishIACScriptStage(stage, iacRecoveryScript)
	if err != nil {
		t.Fatal(err)
	}
	if mode == "mismatched-identity" {
		identity = "different-script-file-identity"
	}
	jobID := uuid()
	parent := document{"id": jobID, "project": "additional", "appid": "owner", "scriptRoot": path, "type": "script", "executor": iacSaltExecutor, "status": "success"}
	sub := document{"id": subID, "parentJobId": jobID, "project": "additional", "appid": "owner", "type": "script", "status": "success",
		"scriptFile": record.Target, "scriptIdentity": identity, "scriptStageSHA256": record.SHA}
	if err := saveDocument(t.Context(), tx, iacJobFamily, jobID, parent); err != nil {
		t.Fatal(err)
	}
	if err := saveDocument(t.Context(), tx, iacSubJobFamily, subID, sub); err != nil {
		t.Fatal(err)
	}
	if mode != "uncommitted" && mode != "replaced" {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Println("ready")
	time.Sleep(time.Minute)
}

func TestIACScriptPreAdmissionRecoversAfterProcessKillPostgres(t *testing.T) {
	db := modelDB(t)
	var schema string
	if err := db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode string
		keep bool
	}{
		{"uncommitted", false}, {"committed", true}, {"mismatched-identity", false}, {"replaced", true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			path, subID := t.TempDir(), uuid()
			source := &Provider{cloudRuntime: &CloudRuntime{
				catalog:      CloudCatalogSettings{SaltScriptRoot: path},
				saltCommands: map[saltCommandKey]saltCommandRegistration{{project: "additional", app: "owner"}: {}},
			}}
			provider := (*Provider)(nil).WithIACScriptScope(source, "additional", "owner")
			s := service{db: db, provider: provider}
			command := exec.Command(os.Args[0], "-test.run=^TestIACScriptPreAdmissionChild$")
			command.Env = append(os.Environ(), "LIVEOPS_IAC_SCRIPT_STAGE_MODE="+tc.mode, "LIVEOPS_IAC_SCRIPT_STAGE_ROOT="+path,
				"LIVEOPS_IAC_SCRIPT_STAGE_SUB="+subID, "LIVEOPS_IAC_SCRIPT_STAGE_SCHEMA="+schema)
			stdout, err := command.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			command.Stderr = os.Stderr
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
			ready := make(chan string, 1)
			go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); ready <- line }()
			select {
			case line := <-ready:
				if line != "ready\n" {
					t.Fatalf("staging child did not report ready: %q", line)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("staging child did not reach its target checkpoint")
			}
			target := filepath.Join(path, "liveops-"+subID+".sh")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := s.sweepIACPackagePreAdmission(ctx, "additional", "owner"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(target); err != nil {
				t.Fatalf("active publication was reclaimed: %v", err)
			}
			if err := command.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := command.Wait(); err == nil {
				t.Fatal("expected forced exit")
			}
			if tc.mode == "replaced" {
				if err := os.Remove(target); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, []byte(iacRecoveryScript), 0640); err != nil {
					t.Fatal(err)
				}
			}
			allowed := func(context.Context, string) (bool, error) { return false, nil }
			if err := ReconcileEnvironment(ctx, db, "additional", "other-app", provider, StorageSources{}, allowed, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(target); err != nil {
				t.Fatalf("foreign application swept the publication: %v", err)
			}
			if err := ReconcileEnvironment(ctx, db, "additional", "owner", provider, StorageSources{}, allowed, nil); err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(target)
			if tc.keep && (err != nil || string(content) != iacRecoveryScript) || !tc.keep && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected retained=%t, got %v, %q", tc.keep, err, content)
			}
			entries, err := os.ReadDir(filepath.Join(path, iacPreAdmissionDir))
			if err != nil || len(entries) != 0 {
				t.Fatalf("staging intents or anchors remain: %v %v", entries, err)
			}
		})
	}
}
