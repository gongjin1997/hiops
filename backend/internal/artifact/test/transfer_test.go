package artifact_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

// The optional large run streams real bytes in both directions. Repeating
// blocks exercises physical reuse without requiring a 10 GiB fixture on disk.
func TestTransferHTTP(t *testing.T) {
	s := artifact.Store{DB: testkit.Environment(t)}
	blocks := 2
	if os.Getenv("HIOPS_TEST_LARGE_FILE") == "1" {
		s = bucket(t, s.DB)
		blocks = 10 << 30 / artifact.BlockBytes
	}
	mux := http.NewServeMux()
	s.RegisterUploads(mux, nil, "/environments/{environment}/artifacts", perm.PermOpsSoftwareWrite, func(w http.ResponseWriter, r *http.Request) (artifact.Owner, bool) { return owner, true })
	mux.HandleFunc("GET /download/{id}", func(w http.ResponseWriter, r *http.Request) {
		stream, err := artifact.Open(r.Context(), s.DB, s.Key, "main", r.PathValue("id"))
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		stream.Serve(w, r, "archive.bin")
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	base := server.URL + httpx.APIV1Prefix + "/environments/main/artifacts/uploads"
	block := bytes.Repeat([]byte{0, 1, 255, 35}, artifact.BlockBytes/4)
	tail := []byte("hiops-tail")
	h := sha256.New()
	for i := range blocks {
		block[3] = byte(i % 8)
		h.Write(block)
	}
	h.Write(tail)
	digest := hex.EncodeToString(h.Sum(nil))
	size := int64(blocks)*artifact.BlockBytes + int64(len(tail))
	post := fmt.Sprintf(`{"sizeBytes":"%d","sha256":"%s"}`, size, digest)
	status := func(resp *http.Response, err error) artifact.UploadProgress {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out artifact.UploadProgress
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&out) != nil {
			t.Fatalf("bad response %d", resp.StatusCode)
		}
		return out
	}
	begin := func() artifact.UploadProgress {
		return status(server.Client().Post(base, "application/json", strings.NewReader(post)))
	}
	start := begin()
	for i := 0; i <= blocks; i++ {
		block[3] = byte(i % 8)
		body := block
		if i == blocks {
			body = tail
		}
		offset := int64(i) * artifact.BlockBytes
		if i == blocks/2 {
			if resumed := begin(); resumed.ID != start.ID || resumed.Received != strconv.FormatInt(offset, 10) {
				t.Fatalf("resume at %d: %v", offset, resumed)
			}
		}
		url := fmt.Sprintf("%s/%s/parts/%d/%s", base, start.ID, offset, store.SHA256Hex(body))
		req, err := http.NewRequestWithContext(t.Context(), "PUT", url, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		progress := status(server.Client().Do(req))
		if progress.Ready != (i == blocks) || progress.Received != strconv.FormatInt(offset+int64(len(body)), 10) {
			t.Fatalf("block %d: %v", i, progress)
		}
		if i%512 == 0 {
			t.Logf("accepted %s bytes", progress.Received)
		}
	}
	file := publish(t, s, start.ID)
	resp, err := server.Client().Get(server.URL + "/download/" + file.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	h.Reset()
	n, err := io.Copy(h, resp.Body)
	if err != nil || resp.ContentLength != size || n != size || hex.EncodeToString(h.Sum(nil)) != digest {
		t.Fatalf("download %d: %v", n, err)
	}
	t.Logf("round trip %d bytes, sha256 %s", size, digest)
}

func TestRangeVerifiesFirstRequestedBlock(t *testing.T) {
	s := artifact.Store{DB: testkit.Environment(t)}
	first := bytes.Repeat([]byte{73}, artifact.BlockBytes)
	last := []byte("last block")
	staged, err := s.Stage(t.Context(), owner, io.MultiReader(bytes.NewReader(first), bytes.NewReader(last)))
	if err != nil {
		t.Fatal(err)
	}
	file := publish(t, s, staged.ID)
	corrupt := func(block []byte) {
		t.Helper()
		res, err := s.DB.ExecContext(t.Context(), `UPDATE artifact_blocks SET body=set_byte(body,0,get_byte(body,0)#1)
WHERE scope=$1 AND sha256=$2`, owner.Env, store.SHA256Hex(block))
		if err != nil {
			t.Fatal(err)
		}
		if n, err := res.RowsAffected(); n != 1 || err != nil {
			t.Fatalf("corrupted %d blocks: %v", n, err)
		}
	}
	check := func(query, validator string, code int, body string) {
		t.Helper()
		r, err := artifact.Open(t.Context(), s.DB, s.Key, owner.Env, file.ID)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/file", nil)
		req.Header.Set("Range", query)
		req.Header.Set("If-Range", validator)
		r.Serve(w, req, "file.bin")
		if w.Code != code {
			t.Fatalf("%s: got HTTP %d, want %d", query, w.Code, code)
		}
		if code == 409 {
			var envelope httpx.ErrorEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || envelope.Error.Code != "ARTIFACT_INTEGRITY" || w.Header().Get("Content-Range") != "" {
				t.Fatalf("%s: expected integrity error before stream, got %v %v", query, envelope, err)
			}
		} else if !bytes.Equal(w.Body.Bytes(), []byte(body)) {
			t.Errorf("%s: bad range response, length=%d", query, w.Body.Len())
		}
	}
	start := fmt.Sprintf("bytes=%d-", artifact.BlockBytes)
	corrupt(first)
	check(start, `"`+file.SHA256+`"`, 206, string(last))
	check("bytes=-5", "", 206, "block")
	check("", "", 409, "")
	check(start, `"different"`, 409, "")
	corrupt(first)
	corrupt(last)
	check("bytes=0-1", "", 206, "II")
	check("bytes=-5", "", 409, "")
	check(start, "", 409, "")
}
