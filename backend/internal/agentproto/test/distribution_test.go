package agentproto_test

import (
	"fmt"
	"testing"
	"testing/fstest"

	"hiops/internal/agentproto"
)

func TestLinuxRelease(t *testing.T) {
	for _, tc := range []struct {
		id, version, variant, marker, want string
	}{
		{"ubuntu", "22.04", "", "", "ubuntu 22.04"},
		{"ubuntu", "24.04", "server", "", "ubuntu 24.04 server"},
		{"ubuntu", "26.04", "", "", "ubuntu 26.04"},
		{"centos", "7", "", "CentOS Linux release 7.9.2009 (Core)", "centos 7 · CentOS Linux release 7.9.2009 (Core)"},
		{"centos", "8", "", "CentOS Stream release 8", "centos 8 · CentOS Stream release 8"},
		{"kylin", "V10", "server", "Kylin Linux Advanced Server V10 SP3", "kylin V10 server · Kylin Linux Advanced Server V10 SP3"},
		{"uos", "20", "server", "UnionTech OS Server 20", "uos 20 server · UnionTech OS Server 20"},
	} {
		root := fstest.MapFS{"etc/os-release": {Data: fmt.Appendf(nil, "ID_LIKE=rhel\nID=%s\nVERSION_ID=\"%s\"\nVARIANT_ID='%s'\n", tc.id, tc.version, tc.variant)},
			"usr/lib/os-release":        {Data: []byte("ID=other\nVERSION_ID=9\nBUILD_ID=other")},
			"etc/" + tc.id + "-release": {Data: []byte(tc.marker + "\nsecond line")}}
		got := agentproto.LocalLinuxRelease(root)
		if got == nil || got.String() != tc.want {
			t.Errorf("%s: %v", tc.want, got)
		}
	}
}

func TestLinuxReleaseNeverInfersCompatibility(t *testing.T) {
	root := fstest.MapFS{"usr/lib/os-release": {Data: []byte("ID=Debian\nVERSION_ID=13\nBUILD_ID=2026.1\n")}}
	if got := agentproto.LocalLinuxRelease(root); got == nil || got.String() != "debian 13 · 2026.1" {
		t.Fatal(got)
	}
	for _, body := range []string{"ID_LIKE=debian\nVERSION_ID=13", "ID=ubuntu\nVERSION=22", "ID=uos\nVERSION_ID=$(which uname)", "ID=../linux\nVERSION_ID=9", "ID=other\nVERSION_ID=9\nBUILD_ID=broken\tidentifier"} {
		root["etc/os-release"] = &fstest.MapFile{Data: []byte(body)}
		if got := agentproto.LocalLinuxRelease(root); got != nil {
			t.Fatalf("incomplete release accepted: %v", got)
		}
	}
}
