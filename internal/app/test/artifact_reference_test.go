package app_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"hiops/internal/software"
)

// Start the second HTTP operation while the competing transaction still owns
// the artifact. Observe the actual row wait before committing that transaction.
func TestArtifactReferenceRacePostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	db := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	const path = "/api/v1/environments/main/software-artifacts"
	for _, first := range []string{"version", "delete"} {
		t.Run(first, func(t *testing.T) {
			var it software.UnifiedArtifactRecord
			identityRequest(t, h, "POST", path, map[string]any{"name": first + ".tgz", "storageLocation": "main/" + first + ".tgz"}, admin, 201, &it)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			exec := func(stmt string) {
				t.Helper()
				if _, err := tx.ExecContext(ctx, stmt, it.ID); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodDelete, path+"/"+it.ID, nil)
			if first == "version" {
				exec("SELECT id FROM software_artifacts WHERE id=$1 FOR KEY SHARE")
				exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,metadata)
 VALUES('first-version','main','main','software_version','version',jsonb_build_object('linkedArtifactId',$1::text))`)
			} else {
				exec("DELETE FROM software_artifacts WHERE id=$1")
				raw, err := json.Marshal(software.SoftwareArtifactCreateRequest{
					ArtifactType: software.ArtifactTypeSoftwareVersion, Name: "second-version", StorageLocation: "main/version",
					Metadata: map[string]any{"linkedArtifactId": it.ID},
				})
				if err != nil {
					t.Fatal(err)
				}
				req = httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(raw))
				req.Header.Set("Content-Type", "application/json")
			}
			req.AddCookie(admin)
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); h.ServeHTTP(w, req) }()
			defer func() {
				_ = tx.Rollback()
				cancel()
				<-done
			}()
			if err := waitArtifactWriter(ctx, tx, done); err != nil {
				t.Fatalf("competing request did not wait for the artifact: %v", err)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			<-done
			if w.Code != http.StatusConflict {
				t.Fatalf("first=%s, HTTP %d %s", first, w.Code, w.Body.String())
			}
			var dangling, events int
			if err = db.QueryRow(`SELECT (SELECT count(*) FROM software_artifacts v WHERE v.metadata->>'linkedArtifactId'=$1
 AND NOT EXISTS(SELECT 1 FROM software_artifacts WHERE id=$1)), (SELECT count(*) FROM audit_env_events
 WHERE resource_type='software.artifact' AND ((resource_id=$1 AND action='software.artifact.delete') OR detail->>'name'='second-version'))`, it.ID).Scan(&dangling, &events); err != nil || dangling != 0 || events != 0 {
				t.Fatalf("dangling=%d events=%d: %v", dangling, events, err)
			}
		})
	}
}

func waitArtifactWriter(ctx context.Context, tx *sql.Tx, done <-chan struct{}) error {
	for {
		var waiting bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			return err
		}
		if waiting {
			return nil
		}
		select {
		case <-done:
			return sql.ErrNoRows
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestArtifactReferenceMetadataPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	db := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	const path = "/api/v1/environments/main/software-artifacts"
	var pkg, version software.UnifiedArtifactRecord
	request := software.SoftwareArtifactCreateRequest{Name: "note.tgz", StorageLocation: "main/note.tgz"}
	identityRequest(t, h, "POST", path, request, admin, 201, &pkg)
	request.Name = "version"
	request.ArtifactType = software.ArtifactTypeSoftwareVersion
	for _, invalid := range []any{false, 123, "   ", []string{pkg.ID}} {
		request.Metadata = map[string]any{"linkedArtifactId": invalid}
		identityRequest(t, h, "POST", path, request, admin, 400, nil)
	}
	request.Metadata = map[string]any{"linkedArtifactId": " " + pkg.ID + " "}
	identityRequest(t, h, "POST", path, request, admin, 201, &version)
	identityRequest(t, h, "DELETE", path+"/"+pkg.ID, nil, admin, 409, nil)
	identityRequest(t, h, "DELETE", path+"/"+version.ID, nil, admin, 200, nil)

	// Preserve nonempty or malformed legacy reference data. A JSON null
	// or an empty array denotes no references.
	for _, refs := range []string{`[{"key":1}]`, `{"unknown":true}`, `"legacy"`} {
		if _, err := db.Exec(`UPDATE software_artifacts SET metadata=jsonb_build_object('externalRefs',$1::jsonb) WHERE id=$2`, refs, pkg.ID); err != nil {
			t.Fatal(err)
		}
		identityRequest(t, h, "DELETE", path+"/"+pkg.ID, nil, admin, 409, nil)
	}
	if _, err := db.Exec(`UPDATE software_artifacts SET metadata='{"externalRefs":null}' WHERE id=$1`, pkg.ID); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "DELETE", path+"/"+pkg.ID, nil, admin, 200, nil)
	identityRequest(t, h, "POST", path, request, admin, 409, nil)
	request.Metadata = map[string]any{"externalRefs": map[string]any{}}
	identityRequest(t, h, "POST", path, request, admin, 400, nil)
	request.Metadata = map[string]any{"externalRefs": []string{}}
	identityRequest(t, h, "POST", path, request, admin, 201, &version)
	identityRequest(t, h, "DELETE", path+"/"+version.ID, nil, admin, 200, nil)
}
