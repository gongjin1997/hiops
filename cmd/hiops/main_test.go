package main

import (
	"flag"
	"strings"
	"testing"
)

// 再装一次、重设密码、卸载都沿用装的时候给的设置。
func TestInstalledSettings(t *testing.T) {
	f := newPlatformFlags("install", "/opt/hiops/data").use("[Service]\nExecStart=/opt/hiops/hiops serve --data /data/hiops --listen :9090\nRestart=always\n")
	if *f.data != "/data/hiops" || *f.listen != ":9090" || *f.cert != "" {
		t.Fatal(*f.data, *f.listen, *f.cert)
	}
	if err := parse(f.FlagSet, []string{"--listen", ":80"}); err != nil || *f.listen != ":80" || *f.data != "/data/hiops" {
		t.Fatal(err, *f.listen, *f.data)
	}
	if f := newPlatformFlags("install", "/opt/hiops/data").use(""); *f.data != "/opt/hiops/data" || *f.listen != ":8080" {
		t.Fatal(*f.data, *f.listen)
	}
}

func TestParse(t *testing.T) {
	for args, want := range map[string]string{
		"dir -o out":   "dir out",
		"-o out dir":   "dir out",
		"dir":          "dir ",
		"dir a b":      "多了参数：a b",
		"dir -o out x": "多了参数：x",
		"":             " ",
	} {
		f := flag.NewFlagSet("", flag.ContinueOnError)
		var dir string
		out := f.String("o", "", "")
		got := ""
		if err := parse(f, strings.Fields(args), &dir); err != nil {
			got = err.Error()
		} else {
			got = dir + " " + *out
		}
		if got != want {
			t.Errorf("%q 得到 %q，应该是 %q", args, got, want)
		}
	}
	f := flag.NewFlagSet("", flag.ContinueOnError)
	if err := parse(f, []string{"--nothing"}); err == nil {
		t.Error("没有的选项要报错")
	}
}
