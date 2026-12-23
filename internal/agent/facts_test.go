package agent

import "testing"

func TestOSName(t *testing.T) {
	for release, want := range map[string]string{
		"PRETTY_NAME=\"Ubuntu 24.04.5 LTS\"\nNAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\n":    "Ubuntu 24.04",
		"NAME=\"CentOS Linux\"\nVERSION=\"7 (Core)\"\nID=\"centos\"\nVERSION_ID=\"7\"\n": "CentOS Linux 7",
		"NAME=\"Kylin Linux Advanced Server\"\nVERSION_ID=\"V10\"\n":                     "Kylin Linux Advanced Server V10",
		"NAME='UnionTech OS Server 20'\nVERSION_ID='20'\n":                               "UnionTech OS Server 20",
		"NAME=Alpine\n": "Alpine",
		"":              "Linux",
	} {
		if got := osNameFrom(release); got != want {
			t.Errorf("得到 %q，应该是 %q", got, want)
		}
	}
}
