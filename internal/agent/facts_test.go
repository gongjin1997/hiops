package agent

import (
	"slices"
	"testing"
)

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

func TestPartitions(t *testing.T) {
	got := partitions(`/dev/mapper/centos-root / xfs rw 0 0
proc /proc proc rw 0 0
tmpfs /run tmpfs rw 0 0
/dev/sda1 /boot ext4 rw 0 0
/dev/sdb1 /data ext4 rw 0 0
/dev/sdb1 /var/lib/docker ext4 rw 0 0
/dev/sdc1 /data\040disk xfs rw 0 0
10.0.0.9:/share /mnt nfs4 rw 0 0
overlay /var/lib/docker/overlay2/x/merged overlay rw 0 0
/dev/sdd1 /etc/hosts ext4 rw 0 0
`)
	if want := []string{"/", "/data", "/data disk"}; !slices.Equal(got, want) {
		t.Fatalf("得到 %q，应该是 %q", got, want)
	}
	if got := partitions("overlay / overlay rw 0 0\n"); !slices.Equal(got, []string{"/"}) {
		t.Fatal("容器里的根目录也要算", got)
	}
}
