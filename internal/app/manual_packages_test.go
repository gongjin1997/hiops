package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/software"
)

func TestManualRepositoryRoundTripAndRetry(t *testing.T) {
	const prefix = httpx.LegacyPrefix + "/foundation/api/file/"
	const token = "1234567890123"
	const name = "config.tar.gz"
	const cloudObject = "/bucket/main/ManualUpload/2.0/config.tar.gz"
	for _, remote := range []bool{false, true} {
		t.Run(strconv.FormatBool(remote), func(t *testing.T) {
			db := environmentTestDB(t)
			opts := Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")}
			var mu sync.Mutex
			objects := map[string][]byte{}
			truncated := false
			loseAcknowledgement := false
			if remote {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS file-reader:") {
						w.WriteHeader(401)
						return
					}
					mu.Lock()
					defer mu.Unlock()
					if r.Method == "PUT" {
						raw, e := io.ReadAll(r.Body)
						if e != nil {
							w.WriteHeader(400)
							return
						}
						objects[r.URL.Path] = raw
						if loseAcknowledgement {
							loseAcknowledgement = false
							w.WriteHeader(http.StatusServiceUnavailable)
							return
						}
						w.WriteHeader(200)
						return
					}
					raw, ok := objects[r.URL.Path]
					if !ok {
						w.WriteHeader(404)
						return
					}
					w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
					if r.Method == "GET" {
						if truncated {
							raw = raw[:len(raw)/2]
						}
						w.Write(raw)
					}
				}))
				defer server.Close()
				opts.Delivery = wire.Options{Storage: objectstore.ObjectStore{Endpoint: server.URL, DefaultBucket: "bucket", AccessKey: "file-reader", SecretKey: "fixture"}}
			}
			s, e := New(context.Background(), db, opts)
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() { closeProjectionScopes(s) })
			envDB := mainEnvDB(t, s)
			h := historicalHandler(t, s, nil)
			admin := loginProjectionUser(t, h, "admin")
			version := "2.0"
			part := func(group string, index int, payload []byte, origin string, success bool) httpx.PortalInput {
				t.Helper()
				var b bytes.Buffer
				form := multipart.NewWriter(&b)
				w, e := form.CreateFormFile("file", group+"-chunk.tar.gz")
				if e != nil {
					t.Fatal(e)
				}
				w.Write(payload)
				form.Close()
				r := httptest.NewRequest("POST", prefix+"upLoadFileToS3", &b)
				r.Header.Set("Content-Type", form.FormDataContentType())
				r.Header.Set("version", version)
				if index >= 0 {
					r.Header.Set("chunkindex", strconv.Itoa(index))
				}
				r.Header.Set("originname", origin)
				r.AddCookie(admin)
				reply := httptest.NewRecorder()
				h.ServeHTTP(reply, r)
				var out httpx.PortalInput
				if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &out) != nil || (out["code"] == "200") != success {
					t.Fatalf("part %d: %s", index, reply.Body.String())
				}
				return out
			}
			part(token, 1, []byte("second"), "", true)
			part(token, 1, []byte("wrong"), "", false)
			part(token, 1, []byte("second"), "", true)
			part(token, 0, []byte("first"), "", true)
			out := part(token, 2, []byte("third"), name, true)
			record := out["data"].(map[string]any)
			if record["fileSize"] != "16" || record["fileUrl"] != "main/ManualUpload/2.0/config.tar.gz" || record["createdBy"] != "initial-admin" {
				t.Fatal(record)
			}
			wantSHA := sha256.Sum256([]byte("firstsecondthird"))
			if record["fileMd5"] != hex.EncodeToString(wantSHA[:]) {
				t.Fatalf("expected SHA-256 digest %s, got %v", hex.EncodeToString(wantSHA[:]), record["fileMd5"])
			}
			if v := part(token, 2, []byte("third"), name, true); v["data"].(map[string]any)["id"] != record["id"] {
				t.Fatal("duplicate receipt")
			}
			part("4444444444444", 0, []byte("bad overwrite"), name, false)
			// Chunks stream through a temporary file; accepted and rejected
			// requests both leave none behind.
			if left, e := filepath.Glob(filepath.Join(software.StagingDirectory(), "manual-uploads", "incoming-*")); e != nil || len(left) != 0 {
				t.Fatalf("streamed chunk files left behind: %v %v", left, e)
			}
			if remote {
				var dupRows int
				if err := envDB.QueryRow("SELECT count(*) FROM software_transfer_files WHERE pathname=$1", "/"+record["fileUrl"].(string)).Scan(&dupRows); err != nil || dupRows != 0 {
					t.Fatalf("remote object store upload must not duplicate into transfer_file, got rows=%d err=%v", dupRows, err)
				}
				mu.Lock()
				same := bytes.Equal(objects[cloudObject], []byte("firstsecondthird"))
				mu.Unlock()
				if !same {
					t.Fatal("wrong signed object bytes")
				}
				version = ""
				const retryToken = "8888888888888"
				const retryName = "ack-lost.tar.gz"
				mu.Lock()
				loseAcknowledgement = true
				mu.Unlock()
				part(retryToken, -1, []byte("retry bytes"), retryName, false)
				var reservations int
				if err := envDB.QueryRow("SELECT version FROM delivery_manual_uploads WHERE token=$1 AND record_id IS NULL", retryToken).Scan(&version); err != nil {
					t.Fatal(err)
				}
				if err := envDB.QueryRow("SELECT count(*) FROM software_artifacts WHERE filename=$1", retryName).Scan(&reservations); err != nil || reservations != 0 {
					t.Fatal("unacknowledged publication", reservations, err)
				}
				part("9999999999999", -1, []byte("another session"), retryName, false)
				version = ""
				part(retryToken, -1, []byte("changed final bytes"), retryName, false)
				part(retryToken, -1, []byte("unexpected extra part"), "", false)
				retried := part(retryToken, -1, []byte("retry bytes"), retryName, true)["data"].(map[string]any)
				mu.Lock()
				valid := len(objects) == 2 && bytes.Equal(objects["/bucket/"+retried["fileUrl"].(string)], []byte("retry bytes"))
				mu.Unlock()
				if !valid || retried["fileSize"] != "11" {
					t.Fatal("lost acknowledgement changed upload key or duplicated bytes", retried)
				}
			}
			fetch := func(random, ok bool) string {
				t.Helper()
				var out httpx.PortalInput
				identityRequest(t, h, "POST", prefix+"downLoadS3FileToLocal", httpx.PortalInput{"bucketName": "bucket", "s3FilePath": record["fileUrl"], "randomTarget": random}, admin, 200, &out)
				if (out["code"] == "200") != ok {
					t.Fatal(out)
				}
				path, _ := out["data"].(string)
				return path
			}
			local := fetch(false, true)
			other := fetch(true, true)
			if local == other || !strings.HasSuffix(other, "/"+name) {
				t.Fatal(local, other)
			}
			if remote {
				mu.Lock()
				truncated = true
				mu.Unlock()
				fetch(false, false)
			}
			res := identityRequest(t, h, "POST", software.TransferPrefix+"downLoadFile", httpx.PortalInput{"tagerFilePath": local}, admin, 200, nil)
			if res.Body.String() != "firstsecondthird" {
				t.Fatal("old intact bytes lost", res.Body.Len())
			}
			var total int
			if e := envDB.QueryRow("SELECT count(*) FROM software_artifacts WHERE storage_location=$1", record["fileUrl"]).Scan(&total); e != nil || total != 1 {
				t.Fatal(total, e)
			}
			if _, e = envDB.Exec("DELETE FROM software_artifacts WHERE id=$1", record["id"]); e != nil {
				t.Fatal(e)
			}
			if e = envDB.QueryRow("SELECT count(*) FROM software_transfer_files WHERE pathname=$1", "/"+record["fileUrl"].(string)).Scan(&total); e != nil || total != 0 {
				t.Fatal("deleted package still published", total, e)
			}
			// A downloaded local copy is independent of the source catalog.
			res = identityRequest(t, h, "POST", software.TransferPrefix+"downLoadFile", httpx.PortalInput{"tagerFilePath": other}, admin, 200, nil)
			if res.Body.String() != "firstsecondthird" {
				t.Fatal("local copy lost after repository deletion")
			}
		})
	}
}
