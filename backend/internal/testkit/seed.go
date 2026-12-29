package testkit

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/software"
)

// Artifact is one uploaded release file of the software repository.
type Artifact struct {
	ID, Env, Name, Version, Filename string
	Content                          []byte
	// Dir keeps the content as a file in that directory, as large uploads are. Without it the
	// content lives in the database.
	Dir string
}

// SeedArtifact stores an uploaded release file and returns its digest. Name, version and file name
// have defaults.
func SeedArtifact(t testing.TB, db *sql.DB, a Artifact) string {
	t.Helper()
	sum := sha256.Sum256(a.Content)
	digest := hex.EncodeToString(sum[:])
	kind, location := "inline", ""
	var body any = a.Content
	var modified int64
	if a.Dir != "" {
		kind, location, body = "local", filepath.Join(a.Dir, digest), nil
		if err := os.WriteFile(location, a.Content, 0600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(location)
		if err != nil {
			t.Fatal(err)
		}
		modified = info.ModTime().UnixNano()
	}
	var text software.TextInspector
	text.Write(a.Content)
	var checked *int64
	if text.Finish() {
		checked = &modified
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO software_artifacts(
 id,environment_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,body,created_by,text_mtime_ns
) VALUES($1,$2,'release',$3,$4,$5,$6,$7,$8,$9,$10,'admin',$11)`, a.ID, a.Env, cmp.Or(a.Name, a.ID), cmp.Or(a.Version, "1.0"), cmp.Or(a.Filename, a.ID),
		digest, len(a.Content), kind, location, body, checked); err != nil {
		t.Fatal(err)
	}
	return digest
}

// SignedByHiops reports whether a received webhook request carries a valid platform signature.
func SignedByHiops(r *http.Request, body []byte, secret string) bool {
	date := strings.TrimSpace(r.Header.Get(httpx.HiopsDateHeader))
	got, err := hex.DecodeString(strings.ToLower(strings.TrimSpace(r.Header.Get(httpx.HiopsSignatureHeader))))
	if secret == "" || date == "" || err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(httpx.CanonicalHiopsHMACString(r.Method, r.URL, body, date)))
	return hmac.Equal(got, mac.Sum(nil))
}
