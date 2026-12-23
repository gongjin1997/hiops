package main

import (
	"encoding/base64"
	"slices"
	"testing"
)

func TestScan(t *testing.T) {
	code := base64.StdEncoding.EncodeToString
	rules, err := parse("# 说明\ns " + code([]byte("badname")) + "\n\nw " + code([]byte("abc")) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	got := scan("好的\nmyBadNames\nfooAbcBar abcd\nHTTPAbc x_abc_y\n  resolution: {integrity: sha512-abc/badname==}\n", rules)
	if want := [][2]int{{2, 2}, {3, 4}, {4, 4}}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
	for _, bad := range []string{"", "x YWJj", "s ???", "s " + code([]byte("("))} {
		if _, err := parse(bad); err == nil {
			t.Fatal(bad)
		}
	}
}
