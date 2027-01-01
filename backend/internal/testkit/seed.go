package testkit

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/httpx"
	"hiops/internal/software"
)

// Artifact is one uploaded release file of the software repository.
type Artifact struct {
	Platform                         *software.TargetPlatform
	ID, Env, Name, Version, Filename string
	Content                          []byte
	CreatedBy                        string
}

func StageDispatch(t testing.TB, db *sql.DB, env, actor, body string) string {
	t.Helper()
	f, err := (artifact.Store{DB: db}).Stage(t.Context(), artifact.Owner{Env: env, Actor: actor, Purpose: "file-dispatch"}, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return f.ID
}

// SeedArtifact uses the production manifest writer. Fixtures must obey the same
// scope, ownership and publication invariants as uploads.
func SeedArtifact(t testing.TB, db *sql.DB, a Artifact) string {
	t.Helper()
	ctx := t.Context()
	o := artifact.Owner{Env: a.Env, Actor: cmp.Or(a.CreatedBy, "admin"), Purpose: artifact.Software}
	file, err := (artifact.Store{DB: db}).Stage(ctx, o, bytes.NewReader(a.Content))
	if err != nil {
		t.Fatal(err)
	}
	InTx(t, db, func(tx *sql.Tx) error {
		if _, err := artifact.Publish(ctx, tx, o, file.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,file_id,created_by,platform)
 VALUES($1,$2,'release',$3,$4,$5,$6,$7,$8)`, a.ID, a.Env, cmp.Or(a.Name, a.ID), cmp.Or(a.Version, "1.0"), cmp.Or(a.Filename, a.ID), file.ID, o.Actor, a.Platform.Encode())
		return err
	})
	return file.SHA256
}

// ManifestFile creates a published platform reference without a local copy.
func ManifestFile(t testing.TB, db *sql.DB, key, content string) artifact.File {
	t.Helper()
	o := artifact.Owner{Actor: "test", Purpose: "product-version"}
	f, err := (artifact.Store{DB: db, Key: key}).Stage(t.Context(), o, strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	InTx(t, db, func(tx *sql.Tx) error { _, err := artifact.Publish(t.Context(), tx, o, f.ID); return err })
	return f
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
