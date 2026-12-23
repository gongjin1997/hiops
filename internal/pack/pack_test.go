package pack

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const good = `name: elasticsearch
title: Elasticsearch
version: 8.10
kind: base
requires: {arch: amd64, cpu: 2, memory: 4G, disk: 512M}
hosts:
  - {role: node, title: 节点, max: 3}
  - {role: kube-master, min: 0}
params:
  - {name: ES_PORT, title: 端口, type: port, default: 9200, on: node}
  - {name: ES_PASSWORD, type: password, generate: true}
  - {name: MODE, type: select, options: [single, {value: cluster, title: 集群}], default: single}
  - {name: CLUSTER}
install:
  - {name: 安装, on: [node], run: ./install.sh, timeout: 10m}
check:
  - {name: 能访问, http: "http://${HIOPS_IP}:${ES_PORT}/"}
outputs:
  - {name: URL, title: 访问地址, value: "http://${HIOPS_FIRST_NODE}:${ES_PORT}"}
  - {name: PASSWORD, value: "${ES_PASSWORD}"}
`

func TestParseFillsDefaults(t *testing.T) {
	s, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if s.Version != "8.10" {
		t.Errorf("版本号要照写的样子保留，得到 %q", s.Version)
	}
	if s.Requires.Memory != 4<<30 || s.Requires.Disk != 512<<20 {
		t.Errorf("大小换算不对：%+v", s.Requires)
	}
	if *s.Hosts[0].Min != 1 || *s.Hosts[1].Min != 0 || s.Hosts[1].Title != "kube-master" {
		t.Errorf("角色默认值不对：%+v", s.Hosts)
	}
	if s.Install[0].Timeout != 600 || s.Check[0].Timeout != defaultCheckTimeout {
		t.Errorf("时长不对：%d %d", s.Install[0].Timeout, s.Check[0].Timeout)
	}
	if s.Outputs[0].Secret || !s.Outputs[1].Secret {
		t.Error("用到密码参数的输出要当密码")
	}
	if s.Params[0].Required() || s.Params[1].Required() || !s.Params[3].Required() {
		t.Error("没有默认值、不能生成、没标可不填的才是必填")
	}
	if s.Params[2].Options[0].Title != "single" || s.Params[2].Options[1].Title != "集群" {
		t.Errorf("下拉项不对：%+v", s.Params[2].Options)
	}
}

func TestParseWithoutHostsUsesOneMachine(t *testing.T) {
	s, err := Parse([]byte("name: a\nversion: 1\ninstall: [{name: 装, run: 'true'}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Hosts) != 1 || s.Hosts[0].Max != 1 || s.Kind != Product {
		t.Errorf("默认装到一台机器、算产品：%+v", s)
	}
}

func TestParseReportsEveryProblemWithLine(t *testing.T) {
	bad := `name: Bad Name
version: 1
kind: other
hosts:
  - {role: node}
params:
  - {name: port, type: port, default: 99999}
  - {name: PW, type: password, default: abc}
  - {name: PATH}
  - {name: DB, from: mysql}
instal:
  - {name: x, run: y}
install:
  - {name: 装, on: nodes, run: a, http: b}
  - run: a
`
	_, err := Parse([]byte(bad))
	var ps Problems
	if !errors.As(err, &ps) {
		t.Fatalf("要返回 Problems，得到 %v", err)
	}
	text := ps.Error()
	for _, want := range []string{
		"第 1 行：name 必填", "第 3 行：kind 写", "第 7 行：参数的 name", "第 7 行：默认值不对：端口是",
		"第 8 行：密码不要写默认值", "第 9 行：参数不能叫 PATH", "第 10 行：from 写成", "第 11 行：不认识的字段 instal",
		"第 14 行：没有角色 nodes", "第 14 行：每一步写 run、http、tcp 里的一个", "第 15 行：每一步都要有 name",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("少了“%s”，得到：\n%s", want, text)
		}
	}
}

func TestParseBrokenYAMLSaysWhere(t *testing.T) {
	for in, want := range map[string]string{
		"name: a\n  version: 1\n": "第 2 行",
		"":                        "内容是空的",
		"name: a\nversion: 1\nrequires: {cpu: 两个}\n":                      "第 3 行：值的写法不对",
		"name: a\nversion: 1\ninstall: [{name: a, run: b, timeout: 5}]\n": "第 3 行：时长写成",
	} {
		_, err := Parse([]byte(in))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q：要有“%s”，得到 %v", in, want, err)
		}
	}
}

func TestExpand(t *testing.T) {
	out, missing := Expand("a ${X} ${y} $X", map[string]string{"X": "1"})
	if out != "a 1 ${y} $X" || len(missing) != 1 || missing[0] != "y" {
		t.Errorf("得到 %q %v", out, missing)
	}
}

func writeTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "files"), 0o755)
	for name, body := range map[string]string{File: good, "install.sh": "echo hi", "files/data.bin": strings.Repeat("x", 5000)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func collect(t *testing.T, file string) (map[string]Entry, string, error) {
	t.Helper()
	got := map[string]Entry{}
	_, strip, err := Read(file, func(e Entry, r io.Reader) error {
		n, err := io.Copy(io.Discard, r)
		if err == nil && n != e.Size {
			t.Errorf("%s 大小 %d，读到 %d", e.Path, e.Size, n)
		}
		got[e.Path] = e
		return err
	})
	return got, strip, err
}

func TestWriteThenRead(t *testing.T) {
	dir := writeTree(t)
	var a, b bytes.Buffer
	if _, err := Write(dir, &a); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(dir, &b); err != nil || !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Errorf("同样的内容打两次要一样（%v）", err)
	}
	file := filepath.Join(t.TempDir(), "p.tar.gz")
	os.WriteFile(file, a.Bytes(), 0o600)
	got, strip, err := collect(t, file)
	if err != nil || strip != "" || len(got) != 3 {
		t.Fatalf("得到 %v %q %v", got, strip, err)
	}
	if !got["install.sh"].Exec || got["files/data.bin"].Exec {
		t.Error(".sh 要可执行，其他文件照原来的权限")
	}
	os.WriteFile(file, a.Bytes()[:a.Len()/2], 0o600)
	if _, _, err := collect(t, file); err == nil || !strings.Contains(err.Error(), "不完整或损坏") {
		t.Errorf("截断的压缩包要说清楚，得到 %v", err)
	}
}

// 链接到文件的打包时换成文件；指向目录的、指空了的说清楚。
func TestWriteFollowsLinks(t *testing.T) {
	dir, outside := writeTree(t), filepath.Join(t.TempDir(), "big.rpm")
	os.WriteFile(outside, []byte("很大的文件"), 0o644)
	os.Symlink(outside, filepath.Join(dir, "files", "es.rpm"))
	file := filepath.Join(t.TempDir(), "p.tar.gz")
	out, _ := os.Create(file)
	if _, err := Write(dir, out); err != nil {
		t.Fatal(err)
	}
	out.Close()
	if got, _, err := collect(t, file); err != nil || got["files/es.rpm"].Size != int64(len("很大的文件")) {
		t.Fatal(got, err)
	}
	for to, want := range map[string]string{t.TempDir(): "指向目录的链接", "/没有/这个": "指向的文件不在"} {
		link := filepath.Join(dir, "files", "bad")
		os.Symlink(to, link)
		if _, err := Write(dir, io.Discard); err == nil || !strings.Contains(err.Error(), "files/bad") || !strings.Contains(err.Error(), want) {
			t.Errorf("要有“%s”，得到 %v", want, err)
		}
		os.Remove(link)
	}
}

func TestReadZipWithOuterDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.zip")
	f, _ := os.Create(file)
	z := zip.NewWriter(f)
	for name, body := range map[string]string{"es/" + File: good, "es/run.sh": "x"} {
		w, _ := z.Create(name)
		io.WriteString(w, body)
	}
	z.Close()
	f.Close()
	got, strip, err := collect(t, file)
	if err != nil || strip != "es/" || len(got) != 2 {
		t.Errorf("得到 %v %q %v", got, strip, err)
	}
}

func TestReadRefusesUnsafeArchives(t *testing.T) {
	write := func(h *tar.Header) string {
		file := filepath.Join(t.TempDir(), "p.tar")
		f, _ := os.Create(file)
		defer f.Close()
		w := tar.NewWriter(f)
		h.Format = tar.FormatUSTAR
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		w.Close()
		return file
	}
	for want, file := range map[string]string{
		"跑到包外面":      write(&tar.Header{Name: "../etc/passwd", Typeflag: tar.TypeReg}),
		"不是普通文件":     write(&tar.Header{Name: "a", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink}),
		"没有 " + File: write(&tar.Header{Name: "a.txt", Typeflag: tar.TypeReg}),
	} {
		if _, _, err := collect(t, file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("要有“%s”，得到 %v", want, err)
		}
	}
	text := filepath.Join(t.TempDir(), "a.txt")
	os.WriteFile(text, []byte("hello"), 0o600)
	if _, _, err := collect(t, text); err == nil || !strings.Contains(err.Error(), "只认") {
		t.Errorf("不是压缩包要说清楚，得到 %v", err)
	}
}
