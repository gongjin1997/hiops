package core

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/proto"
)

const simple = "name: es\nversion: %s\ninstall:\n  - name: 装\n    run: echo %s\n"

func TestPackages(t *testing.T) {
	c := open(t)
	yaml := func(version, body string) string {
		return strings.Replace(strings.Replace(simple, "%s", version, 1), "%s", body, 1)
	}
	first := addPackage(t, c, yaml("1.9.0", "a"))
	if again := addPackage(t, c, yaml("1.9.0", "a")); again.CreatedAt != first.CreatedAt {
		t.Fatal("一样的包再加一次不该变")
	}
	addPackage(t, c, yaml("1.10.0", "b"))
	all, err := c.Packages()
	if err != nil || len(all) != 2 || all[0].Version != "1.10.0" {
		t.Fatal("新版本应该在前", all, err)
	}

	dir := filepath.Join(c.ImportDir(), "es")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "package.yaml"), []byte(yaml("1.9.0", "changed")), 0o600)
	os.WriteFile(filepath.Join(c.ImportDir(), "坏的.tar.gz"), []byte("不是压缩包"), 0o600)
	if in, err := c.Incomings(); err != nil || len(in) != 2 {
		t.Fatal(in, err)
	}
	var exists *ErrExists
	if _, err := c.Import("es", "admin", false); !errors.As(err, &exists) {
		t.Fatal("同版本不同内容要先问", err)
	}
	if p, err := c.Import("es", "admin", true); err != nil || p.Digest == first.Digest {
		t.Fatal(p, err)
	}
	_, err = c.Import("坏的.tar.gz", "admin", false)
	refused(t, err, "")
	_, err = c.Import("../hiops.db", "admin", false)
	refused(t, err, "文件名不对")
	_, err = c.Upload(bytes.NewReader([]byte("x")), "admin", false)
	refused(t, err, "")
}

func TestDeletePackage(t *testing.T) {
	c := open(t)
	h := host(t, c, "node-1", "10.0.0.1")
	p := addPackage(t, c, "name: es\nversion: 1\ninstall:\n  - {name: 装, run: echo}\n")
	i, err := c.Create(Request{Env: h.Env, Name: "ES", Package: "es", Version: "1", Hosts: map[string][]string{"node": {h.ID}}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	finish(t, c, h)
	_, err = c.DeletePackage("es", "1")
	refused(t, err, "ES 正在用")
	if _, err := c.Uninstall(i.ID, false, "admin"); err != nil {
		t.Fatal(err)
	}
	finish(t, c, h)
	status(t, c, i.ID, StatusRemoved)
	blob, _ := c.Blob(p.Files[0].Sum)
	long := time.Now().Add(-2 * time.Hour)
	os.Chtimes(blob, long, long)
	if _, err := c.DeletePackage("es", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(blob); err == nil {
		t.Fatal("没人用的文件应该清掉")
	}
	if out, err := c.Outputs(i); err != nil || len(out) != 0 {
		t.Fatal("包没了也要能看以前的安装", out, err)
	}
}

func TestCompareVersions(t *testing.T) {
	order := []string{"0.9", "1.0-rc1", "1.0-rc2", "1.0", "1.0.1", "1.9", "1.10", "2.0.0", "10"}
	for i := range order {
		for j := range order {
			got := CompareVersions(order[i], order[j])
			if (got < 0) != (i < j) || (got == 0) != (i == j) {
				t.Errorf("%s 和 %s 比出来 %d", order[i], order[j], got)
			}
		}
	}
	if CompareVersions("v1.0", "1.0.0") != 0 {
		t.Error("v1.0 和 1.0.0 一样")
	}
}

func TestHosts(t *testing.T) {
	c := open(t)
	h := host(t, c, "node-1", "10.0.0.1")
	if again := host(t, c, "node-1", "10.0.0.1"); again.ID != h.ID {
		t.Fatal("同一台机器重新接入，编号不该变")
	}
	if _, err := c.DeleteHost(h.ID); err != nil {
		t.Fatal(err)
	}
	if all, _ := c.Hosts(h.Env); len(all) != 0 {
		t.Fatal(all)
	}
	if back := host(t, c, "node-1", "10.0.0.1"); back.ID != h.ID || back.Deleted {
		t.Fatal("删过的机器接回来应该恢复", back)
	}
	token, _, _ := c.JoinToken(h.Env, "admin")
	j, err := c.Join(proto.Join{Token: token, Name: "node-2", IP: "10.0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.HostBy(j.ID + "." + j.Secret); err != nil || got.Name != "node-2" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"", j.ID, j.ID + ".x", "x." + j.Secret} {
		if _, err := c.HostBy(bad); err == nil {
			t.Fatalf("%q 不该通过", bad)
		}
	}
	_, err = c.UpdateHost(j.ID, "node-1", "10.0.0.1")
	refused(t, err, "同名同地址")
	if h, err := c.UpdateHost(j.ID, "node-3", "10.0.0.3"); err != nil || h.IP != "10.0.0.3" {
		t.Fatal(h, err)
	}
	_, err = c.Join(proto.Join{Token: "过期的", Name: "x", IP: "10.0.0.9"})
	refused(t, err, "已过期")
	_, err = c.DeleteEnv(h.Env)
	refused(t, err, "不能删")
}
