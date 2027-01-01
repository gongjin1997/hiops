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
