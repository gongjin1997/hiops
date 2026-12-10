package salt_test

import (
	"testing"

	"hiops/internal/node/salt"
)

func TestValidTargetSelector(t *testing.T) {
	for _, ok := range []string{"host-01", "192.0.2.10", "node_a.prod", "2001:db8::1"} {
		if !salt.ValidTargetSelector(ok) {
			t.Errorf("expected %q valid", ok)
		}
	}
	for _, bad := range []string{"", "*", "host*", "a b", "../etc", "a;id"} {
		if salt.ValidTargetSelector(bad) {
			t.Errorf("expected %q invalid", bad)
		}
	}
}

func TestValidHashDigest(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	md5 := "0123456789abcdef0123456789abcdef"
	for _, ok := range []string{sha, "sha256=" + sha, "sha256:" + sha, md5, "md5=" + md5, "md5:" + md5} {
		if !salt.ValidHashDigest(ok) {
			t.Errorf("expected %q valid", ok)
		}
	}
	for _, bad := range []string{"", "not-a-hash", "sha256=xyz", "sha1=" + md5} {
		if salt.ValidHashDigest(bad) {
			t.Errorf("expected %q invalid", bad)
		}
	}
}

func TestValidManagedPath(t *testing.T) {
	const root = "/opt/hiops/files/"
	if !salt.ValidManagedPath(root, "/opt/hiops/files/app/config.yaml") {
		t.Fatal("expected nested file valid")
	}
	for _, bad := range []string{"", "/etc/passwd", "/opt/hiops/files", "/opt/hiops/files/../etc/passwd", "/opt/hiops/files/a\nb"} {
		if salt.ValidManagedPath(root, bad) {
			t.Errorf("expected %q invalid", bad)
		}
	}
}

func TestNormalizeCheckStatus(t *testing.T) {
	cases := map[string]string{
		"ok":         "ok",
		"online":     "ok",
		"timeout":    "timeout",
		"rejected":   "rejected",
		"denied":     "denied",
		"unaccepted": "unaccepted",
		"":           "unregistered",
		"unknown":    "unregistered",
	}
	for in, want := range cases {
		if got := salt.NormalizeCheckStatus(in); got != want {
			t.Errorf("NormalizeCheckStatus(%q) = %q, want %q", in, got, want)
		}
	}
}
