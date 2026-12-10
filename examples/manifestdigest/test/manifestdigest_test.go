package manifestdigest_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hiops/examples/manifestdigest"
)

const (
	// The digest docs/交付清单格式.md shows today is the digest of empty content.
	emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	// {"steps":[]}, the content the doc example test writes.
	stepsSHA256 = "4430e7786edc0f8419f02e909c15422ebf572287a58132d8f6f33250ce053121"
)

func kit(t *testing.T, files map[string]string) (string, *os.Root) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return dir, root
}

func problemPaths(r manifestdigest.Result) []string {
	var out []string
	for _, p := range r.Problems {
		out = append(out, p.Path)
	}
	return out
}

func TestDigestsAreCompared(t *testing.T) {
	_, root := kit(t, map[string]string{
		"deploy/orders-deploy.json": `{"steps":[]}`,
		"bin/orders.tar.gz":         "payload",
		"docs/readme.txt":           "notes",
	})
	actual, err := manifestdigest.FileSHA256(root, "deploy/orders-deploy.json")
	if err != nil {
		t.Fatal(err)
	}
	r := manifestdigest.Verify(root, []manifestdigest.Artifact{
		{Path: "deploy/orders-deploy.json", SHA256: strings.ToUpper(actual)},
		{Path: "bin/orders.tar.gz", SHA256: emptySHA256}, // the wrong digest from the doc example
		{Path: "docs/readme.txt", MD5: "d41d8cd98f00b204e9800998ecf8427e"},
	})
	if r.OK() {
		t.Fatal("a kit with a wrong digest passed")
	}
	if !reflect.DeepEqual(r.Verified, []string{"deploy/orders-deploy.json"}) ||
		!reflect.DeepEqual(problemPaths(r), []string{"bin/orders.tar.gz"}) ||
		!reflect.DeepEqual(r.Undeclared, []string{"docs/readme.txt"}) {
		t.Fatalf("Verify = %+v", r)
	}
	if !strings.Contains(r.Problems[0].String(), "摘要不一致") {
		t.Fatalf("problem %q does not say the digest differs", r.Problems[0])
	}
}

func TestReplacedFileIsCaught(t *testing.T) {
	dir, root := kit(t, map[string]string{"bin/app.tar.gz": "release 1"})
	digest, err := manifestdigest.FileSHA256(root, "bin/app.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	manifest := []manifestdigest.Artifact{{Path: "bin/app.tar.gz", SHA256: digest}}
	if r := manifestdigest.Verify(root, manifest); !r.OK() {
		t.Fatalf("intact kit: %+v", r)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "app.tar.gz"), []byte("release 1, patched"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := manifestdigest.Verify(root, manifest); r.OK() {
		t.Fatal("a file replaced after import passed the check before transfer")
	}
}

func TestPathsStayInsideTheKit(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, root := kit(t, map[string]string{"bin/app.tar.gz": "x"})
	if err := os.Symlink(outside, filepath.Join(dir, "bin", "link.txt")); err != nil {
		t.Fatal(err)
	}
	r := manifestdigest.Verify(root, []manifestdigest.Artifact{
		{Path: "bin/link.txt", SHA256: emptySHA256},
		{Path: "../" + filepath.Base(filepath.Dir(outside)) + "/secret.txt", SHA256: emptySHA256},
		{Path: "bin", SHA256: emptySHA256},
		{Path: "bin/missing", SHA256: emptySHA256},
		{Path: "bin/app.tar.gz", SHA256: "not-hex"},
	})
	if got := problemPaths(r); len(got) != 5 {
		t.Fatalf("problems = %v, want all five entries refused", r.Problems)
	}
}

func TestDocExampleDigest(t *testing.T) {
	_, root := kit(t, map[string]string{"orders-deploy.json": `{"steps":[]}`})
	got, err := manifestdigest.FileSHA256(root, "orders-deploy.json")
	if err != nil {
		t.Fatal(err)
	}
	if got != stepsSHA256 {
		t.Fatalf("digest of the doc example content = %s, want %s; fix the example in docs/交付清单格式.md to this value", got, stepsSHA256)
	}
}
