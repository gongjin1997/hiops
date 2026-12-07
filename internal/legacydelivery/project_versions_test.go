package legacydelivery

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"liveops/internal/legacyobject"
)

type versionResponse struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Data    []string `json:"data"`
}

func TestProjectVersionsStorage(t *testing.T) {
	localRoot, objectRoot := t.TempDir(), t.TempDir()
	for _, file := range []string{
		"1.2.3.4/descriptor.yaml", "99.0.99.99/templates/definition.json", "0.0.0.0/specs.yaml", "10.2.3.4/README",
		"01.2.3.4/descriptor.yaml", "archive/9.9.9.9/package", "100.0.0.1/specs.yaml", "5.6.7.8", "1.2.3/README", "1.2.3.4-beta/README",
	} {
		for _, root := range []string{localRoot, objectRoot} {
			writeVersionFixture(t, root, file)
		}
	}
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := serveVersionBucket(w, r, objectRoot); err != nil {
			t.Errorf("fixture source: %v", err)
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
		}
	}))
	defer objects.Close()
	oracle := startVersionOracle(t, localRoot, objects)

	obs := legacyobject.ObjectStore{Endpoint: objects.URL, DefaultBucket: "fixture-target", AccessKey: "fixture-key", SecretKey: "fixture-only"}
	local := Options{VersionSourceDir: localRoot}
	remote := Options{Storage: obs, VersionSourceBucket: "fixture-source"}
	want := []string{"0.0.0.0", "1.2.3.4", "10.2.3.4", "99.0.99.99"}
	verify := func(t *testing.T, goOpts Options, originalMode, body string, expected []string) {
		t.Helper()
		goRes := postVersionMux(t, goOpts, body)
		if goRes.Code != "200" || goRes.Message != "SUCCESS" || goRes.Data == nil {
			t.Fatalf("unexpected Go result: %+v", goRes)
		}
		sorted := append([]string{}, goRes.Data...)
		sort.Strings(sorted)
		if !reflect.DeepEqual(sorted, expected) {
			t.Fatalf("version options %v, expected %v", sorted, expected)
		}
		if oracle != "" {
			old := callVersionOracle(t, oracle, originalMode, body)
			if !reflect.DeepEqual(old, goRes) {
				t.Fatalf("original result %+v, Go %+v", old, goRes)
			}
		}
	}
	t.Run("SFS-configured-root", func(t *testing.T) { verify(t, local, "sfs", `{}`, want) })
	t.Run("OBS-source-bucket-and-continuation", func(t *testing.T) {
		verify(t, remote, "obs", `{"bucketName":"fixture-target","prefix":"archive/","path":"unused"}`, want)
	})
	t.Run("OBS-default-bucket", func(t *testing.T) {
		fallback := obs
		fallback.DefaultBucket = "fixture-source"
		verify(t, Options{Storage: fallback}, "obs", ``, want)
	})
	t.Run("storage-changes-are-visible", func(t *testing.T) {
		for _, root := range []string{localRoot, objectRoot} {
			writeVersionFixture(t, root, "2.3.4.5/package.yaml")
			if err := os.RemoveAll(filepath.Join(root, "1.2.3.4")); err != nil {
				t.Fatal(err)
			}
		}
		expected := []string{"0.0.0.0", "10.2.3.4", "2.3.4.5", "99.0.99.99"}
		verify(t, local, "sfs", ``, expected)
		verify(t, remote, "obs", ``, expected)
	})
	t.Run("empty-configured-stores", func(t *testing.T) {
		for _, root := range []string{localRoot, objectRoot} {
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
					t.Fatal(err)
				}
			}
		}
		verify(t, local, "sfs", ``, []string{})
		verify(t, remote, "obs", ``, []string{})
	})
	t.Run("missing-config", func(t *testing.T) {
		goRes := postVersionMux(t, Options{}, `{}`)
		if goRes.Code != "5000" || goRes.Message != "未配置有效的工程版本制品源" || goRes.Data == nil || len(goRes.Data) != 0 {
			t.Fatalf("unexpected missing-config result: %+v", goRes)
		}
		if oracle != "" {
			old := callVersionOracle(t, oracle, "missing", `{}`)
			if old.Code != goRes.Code || old.Data == nil || len(old.Data) != 0 {
				t.Fatalf("unexpected original missing-config result: %+v", old)
			}
		}
	})
}

func TestProjectVersionsUnavailableOrUnscopedSource(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(root, "7.8.9.0")); err != nil {
		t.Fatal(err)
	}
	if out := postVersionMux(t, Options{VersionSourceDir: root}, `{}`); out.Code != "200" || !reflect.DeepEqual(out.Data, []string{}) {
		t.Fatal(out)
	}
	if out := postVersionMux(t, Options{VersionSourceDir: "relative/root"}, `{}`); out.Code != "5000" {
		t.Fatal(out)
	}
	if out := postVersionMux(t, Options{VersionSourceDir: filepath.Join(root, "unmounted")}, `{}`); out.Code != "201" || !reflect.DeepEqual(out.Data, []string{}) {
		t.Fatal(out)
	}
	for _, tc := range []struct{ name, page string }{
		{"broken-xml", `<ListBucketResult>`},
		{"missing-truncation-indicator", `<ListBucketResult/>`},
		{"repeated-continuation", `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>again</NextContinuationToken></ListBucketResult>`},
		{"not-authorized", ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("continuation-token") == "" {
					_, _ = io.WriteString(w, `<ListBucketResult><CommonPrefixes><Prefix>1.2.3.4/</Prefix></CommonPrefixes><IsTruncated>true</IsTruncated><NextContinuationToken>again</NextContinuationToken></ListBucketResult>`)
					return
				}
				if tc.page == "" {
					w.WriteHeader(http.StatusForbidden)
				}
				_, _ = io.WriteString(w, tc.page)
			}))
			defer remote.Close()
			opts := Options{Storage: legacyobject.ObjectStore{Endpoint: remote.URL, DefaultBucket: "source", AccessKey: "fixture-key", SecretKey: "fixture-only"}}
			if out := postVersionMux(t, opts, `{}`); out.Code != "201" || !reflect.DeepEqual(out.Data, []string{}) {
				t.Fatal(out)
			}
		})
	}
}

func postVersionMux(t *testing.T, opts Options, body string) versionResponse {
	t.Helper()
	mux := http.NewServeMux()
	Register(mux, nil, nil, opts)
	req := httptest.NewRequest(http.MethodPost, ProjectVersionsPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	return decodeVersionResponse(t, res.Code, res.Body)
}

func callVersionOracle(t *testing.T, base, mode, body string) versionResponse {
	t.Helper()
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Post(base+"/"+mode+ProjectVersionsPath, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return decodeVersionResponse(t, resp.StatusCode, resp.Body)
}

func decodeVersionResponse(t *testing.T, status int, r io.Reader) versionResponse {
	t.Helper()
	var response versionResponse
	if status != http.StatusOK {
		t.Fatalf("unexpected HTTP status: %d", status)
	}
	if err := json.NewDecoder(r).Decode(&response); err != nil {
		t.Fatal(err)
	}
	return response
}

func writeVersionFixture(t *testing.T, root, file string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
}

// Read the files independently on each request to derive the root prefixes and
// bare object keys, emulating the ListObjectsV2 protocol for both clients.
func serveVersionBucket(w http.ResponseWriter, r *http.Request, root string) error {
	query := r.URL.Query()
	if r.Method != http.MethodGet || r.URL.Path != "/fixture-source/" || query.Get("list-type") != "2" || query.Get("delimiter") != "/" || query.Has("prefix") {
		return fmt.Errorf("unexpected bucket listing %s %s", r.Method, r.URL.RequestURI())
	}
	if !validFixtureStorageSignature(r) {
		return fmt.Errorf("invalid fixture signing for %q", r.URL.EscapedPath())
	}
	var bare []string
	prefixSet := make(map[string]bool)
	if err := filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		key, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		if prefix, _, nested := strings.Cut(filepath.ToSlash(key), "/"); nested {
			prefixSet[prefix+"/"] = true
		} else {
			bare = append(bare, key)
		}
		return nil
	}); err != nil {
		return err
	}
	var prefixes []string
	for prefix := range prefixSet {
		prefixes = append(prefixes, prefix)
	}
	sort.Strings(prefixes)
	const pageToken = "fixture+cursor/="
	const pageSize = 2
	var start int
	if token := query.Get("continuation-token"); token != "" {
		tail, ok := strings.CutPrefix(token, pageToken)
		n, err := strconv.Atoi(tail)
		if !ok || err != nil || n < 1 || n >= len(prefixes) {
			return fmt.Errorf("invalid fixture continuation")
		}
		start = n
	}
	end := min(start+pageSize, len(prefixes))
	// Each CommonPrefixes element contains one Prefix in the S3 response.
	w.Header().Set("Content-Type", "application/xml")
	var parts struct {
		XMLName   xml.Name                  `xml:"ListBucketResult"`
		Namespace string                    `xml:"xmlns,attr"`
		Name      string                    `xml:"Name"`
		Delimiter string                    `xml:"Delimiter"`
		Truncated bool                      `xml:"IsTruncated"`
		Next      string                    `xml:"NextContinuationToken,omitempty"`
		Prefixes  []struct{ Prefix string } `xml:"CommonPrefixes"`
		Objects   []struct{ Key string }    `xml:"Contents"`
	}
	parts.Namespace = "http://s3.amazonaws.com/doc/2006-03-01/"
	parts.Name = "fixture-source"
	parts.Delimiter = "/"
	parts.Truncated = end < len(prefixes)
	if parts.Truncated {
		parts.Next = pageToken + strconv.Itoa(end)
	}
	for _, prefix := range prefixes[start:end] {
		parts.Prefixes = append(parts.Prefixes, struct{ Prefix string }{prefix})
	}
	if start == 0 {
		for _, key := range bare {
			parts.Objects = append(parts.Objects, struct{ Key string }{key})
		}
	}
	return xml.NewEncoder(w).Encode(parts)
}

func validFixtureStorageSignature(r *http.Request) bool {
	var amz []string
	for key, values := range r.Header {
		if key := strings.ToLower(key); strings.HasPrefix(key, "x-amz-") {
			amz = append(amz, key+":"+strings.Join(values, ",")+"\n")
		}
	}
	sort.Strings(amz)
	date := r.Header.Get("Date")
	if r.Header.Get("X-Amz-Date") != "" {
		date = ""
	}
	canon := strings.Join([]string{r.Method, r.Header.Get("Content-MD5"), r.Header.Get("Content-Type"), date}, "\n") + "\n" + strings.Join(amz, "") + r.URL.EscapedPath()
	mac := hmac.New(sha1.New, []byte("fixture-only"))
	_, _ = io.WriteString(mac, canon)
	return hmac.Equal([]byte(r.Header.Get("Authorization")), []byte("AWS fixture-key:"+base64.StdEncoding.EncodeToString(mac.Sum(nil))))
}

func startVersionOracle(t *testing.T, root string, objects *httptest.Server) string {
	t.Helper()
	cp := os.Getenv("LIVEOPS_PROJECT_VERSIONS_ORACLE_CLASSPATH")
	if cp == "" {
		return ""
	}
	_, objectPort, err := net.SplitHostPort(objects.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	portFile := filepath.Join(work, "http-port")
	logPath := filepath.Join(work, "oracle.log")
	logSettings := filepath.Join(work, "logback-test.xml")
	if err := os.WriteFile(logSettings, []byte(`<configuration><root level="OFF"/></configuration>`), 0600); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	cmd := exec.Command("java", "-Dlogback.configurationFile="+logSettings, "-cp", cp, "legacydelivery.oracle.ProjectVersionsOracle", work, root, objectPort, portFile)
	cmd.Dir, cmd.Stdout, cmd.Stderr = work, log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		if err := cmd.Process.Kill(); err == nil {
			<-done
		}
		if t.Failed() {
			b, _ := os.ReadFile(logPath)
			t.Logf("released version oracle log:\n%s", b)
		}
	})
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(portFile)
		if n, err := strconv.Atoi(string(b)); err == nil && n > 0 && n <= 65535 {
			return "http://127.0.0.1:" + string(b)
		}
		select {
		case err := <-done:
			t.Fatalf("released service stopped during startup: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Fatal("released service did not open a loopback port")
	return ""
}
