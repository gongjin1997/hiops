package testkit

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/store"
)

// FileKey is used for tests that require an encrypted store.
const FileKey = "8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d"

func ConfigUpload(t testing.TB, db *sql.DB, env, actor, key, body string) string {
	t.Helper()
	f, err := (artifact.Store{DB: db, Key: key}).Stage(t.Context(), artifact.Owner{Env: env, Actor: actor, Purpose: artifact.Configuration}, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return f.ID
}

func SeedConfigRevision(t testing.TB, db *sql.DB, key, env, file, version string, revision int, body string) {
	t.Helper()
	id := ConfigUpload(t, db, env, "test", key, body)
	InTx(t, db, func(tx *sql.Tx) error {
		if _, err := artifact.Publish(t.Context(), tx, artifact.Owner{Env: env, Actor: "test", Purpose: artifact.Configuration}, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(t.Context(), `INSERT INTO config_file_revisions(environment_id,file_id,revision,version_id,artifact_id) VALUES($1,$2,$3,$4,$5)`, env, file, revision, version, id)
		return err
	})
}

// ScriptUpload stages a file for API tests that inject their own actor.
func ScriptUpload(t testing.TB, db *sql.DB, env, actor, body string) string {
	t.Helper()
	f, err := (artifact.Store{DB: db}).Stage(t.Context(), artifact.Owner{Env: env, Actor: actor, Purpose: "script"}, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return f.ID
}

// ScriptFile publishes an immutable file for direct SQL fixtures.
func ScriptFile(t testing.TB, db *sql.DB, env, body string) string {
	t.Helper()
	id := ScriptUpload(t, db, env, "test", body)
	InTx(t, db, func(tx *sql.Tx) error {
		_, err := artifact.Publish(t.Context(), tx, artifact.Owner{Env: env, Actor: "test", Purpose: "script"}, id)
		return err
	})
	return id
}

func ScriptBody(t testing.TB, db *sql.DB, env, id string) string {
	t.Helper()
	f, err := artifact.Open(t.Context(), db, "", env, id)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// UploadFile follows the same streaming endpoints as the browser, including
// accepted offsets and a separate file reference for the final request.
func UploadFile(t testing.TB, base string, data []byte, request func(method, path string, body any, headers map[string]string) *http.Response) string {
	t.Helper()
	send := func(method, url string, body any, headers map[string]string) artifact.UploadProgress {
		res := request(method, url, body, headers)
		defer res.Body.Close()
		var progress artifact.UploadProgress
		if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&progress) != nil || progress.ID == "" || progress.ChunkBytes != artifact.BlockBytes {
			t.Fatalf("file upload HTTP %d", res.StatusCode)
		}
		return progress
	}
	progress := send("POST", base, artifact.StartUpload{Size: fmt.Sprint(len(data)), SHA256: store.SHA256Hex(data)}, nil)
	for !progress.Ready {
		var offset int
		if _, err := fmt.Sscan(progress.Received, &offset); err != nil || offset < 0 || offset >= len(data) {
			t.Fatal("invalid upload cursor")
		}
		part := data[offset:min(len(data), offset+progress.ChunkBytes)]
		url := fmt.Sprintf("%s/%s/parts/%d/%s", base, progress.ID, offset, store.SHA256Hex(part))
		next := send("PUT", url, bytes.NewReader(part), map[string]string{"Content-Type": "application/octet-stream"})
		if next.ID != progress.ID || next.Received != fmt.Sprint(offset+len(part)) {
			t.Fatal("file upload receipt")
		}
		progress = next
	}
	return progress.ID
}
