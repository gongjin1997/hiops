package web

import (
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func get(t *testing.T, method, path, encoding string) (*http.Response, string) {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Accept-Encoding", encoding)
	w := httptest.NewRecorder()
	Handler().ServeHTTP(w, r)
	res := w.Result()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

func TestPages(t *testing.T) {
	var script string
	for _, path := range []string{"/", "/login", "/installs/abc", "/console/hosts"} { // 旧地址也给页面，前端会带到首页
		res, body := get(t, "GET", path, "")
		if res.StatusCode != 200 || !strings.Contains(body, `<div id="root">`) || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Security-Policy") == "" {
			t.Fatal(path, res.StatusCode, res.Header)
		}
		script = regexp.MustCompile(`/assets/index-[0-9a-f]+\.js`).FindString(body)
	}
	plain, text := get(t, "GET", script, "")
	small, packed := get(t, "GET", script, "gzip, deflate")
	if plain.StatusCode != 200 || !strings.HasPrefix(plain.Header.Get("Content-Type"), "text/javascript") || !strings.Contains(plain.Header.Get("Cache-Control"), "immutable") {
		t.Fatal(script, plain.StatusCode, plain.Header)
	}
	if small.Header.Get("Content-Encoding") != "gzip" || !strings.HasPrefix(small.Header.Get("Content-Type"), "text/javascript") || len(packed) >= len(text) {
		t.Fatal(small.Header, len(packed), len(text))
	}
	if res, _ := get(t, "GET", "/favicon.ico", ""); res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/svg+xml" {
		t.Fatal(res.StatusCode, res.Header)
	}
	if res, _ := get(t, "GET", "/assets/none.js", ""); res.StatusCode != 404 || res.Header.Get("Cache-Control") != "" {
		t.Fatal(res.StatusCode, res.Header)
	}
	if res, _ := get(t, "POST", "/installs", ""); res.StatusCode != 405 {
		t.Fatal(res.StatusCode)
	}
}

// 压缩过的文件是构建时生成、一起提交的，和原文件对不上的话，用户看到的就是旧页面。
func TestCompressedFilesMatch(t *testing.T) {
	names, err := fs.Glob(files, "dist/assets/*.gz")
	if err != nil || len(names) == 0 {
		t.Fatal(names, err)
	}
	for _, name := range names {
		f, err := files.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		z, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(name, err)
		}
		got, err := io.ReadAll(z)
		want, missing := files.ReadFile(strings.TrimSuffix(name, ".gz"))
		if err != nil || missing != nil || string(got) != string(want) {
			t.Errorf("%s 和原文件对不上：%v %v", name, err, missing)
		}
	}
}
