package agentproto_test

import (
	"strings"
	"testing"

	"hiops/internal/agentproto"
)

func TestCollectionSelectionContract(t *testing.T) {
	// Any canonical absolute directory can be registered (2026-12-15).
	for _, root := range []string{"/", "/etc", "/root", "/home", "/opt", "/var/log", "/var/log/application", "/opt/shop/reports", "/srv/sample", "/tmp/fixture",
		"/proc/self/fd", "/run/secrets", "/var/lib/hiops/config", "/var/lib/retired/config", "/opt/retired", "/tmp/.private"} {
		if !agentproto.ValidCollectionDirectory(root) {
			t.Fatalf("directory %q rejected", root)
		}
	}
	for _, root := range []string{"", "var/log", "/data/../keys", "/var//log", "/var/log/", "/var/./log", "/var/log\n", "/var\\log"} {
		if agentproto.ValidCollectionDirectory(root) {
			t.Fatalf("malformed directory %q accepted", root)
		}
	}
	opt := agentproto.CollectionOptions{DirectoryID: strings.Repeat("a", 32), Revision: 1, TailBytes: 3}
	if !agentproto.ValidCollectionSelection("sub/a.log", &opt, false) || agentproto.ValidCollectionSelection("sub/a.log", &opt, true) {
		t.Fatal("unresolved grant")
	}
	opt.Root = "/tmp/fixture"
	if !agentproto.ValidCollectionSelection("sub/a.log", &opt, true) || agentproto.ValidCollectionSelection("sub/a.log", &opt, false) {
		t.Fatal("root exposure")
	}
	bind := func(v agentproto.CollectionOptions) string {
		return agentproto.CollectionReadBinding("target", "main", "user", "sub/a.log", &v)
	}
	baseline := bind(opt)
	for i := 0; i < 4; i++ {
		other := opt
		switch i {
		case 0:
			other.TailBytes++
		case 1:
			other.Revision++
		case 2:
			other.Root += "/other"
		case 3:
			other.DirectoryID = strings.Repeat("b", 32)
		}
		if bind(other) == baseline {
			t.Fatal("authorization not bound to all fields")
		}
	}
	path := agentproto.CollectionRoot + "/a.log"
	if agentproto.ValidCollectionSelection(path, nil, true) || !agentproto.ValidCollectionSelection(path, &agentproto.CollectionOptions{}, true) {
		t.Fatal("work requires explicit options even for complete workspace files")
	}
}

func TestCollectionWindowLimits(t *testing.T) {
	const max = 1 << 30
	for _, tc := range []struct {
		size, tail, offset, length int64
		valid                      bool
	}{
		{0, 1, 0, 0, false}, {1, -1, 0, 0, false}, {1, 0, 0, 1, true}, {1, 1, 0, 1, true}, {1, max, 0, 1, true},
		{max, 0, 0, max, true}, {max + 1, 0, 0, max + 1, true}, {max + 1, max, 1, max, true}, {max + 1, max + 1, 0, max + 1, true}, {1<<63 - 1, 0, 0, 1<<63 - 1, true},
		{1 << 62, 1, (1 << 62) - 1, 1, true},
	} {
		r, ok := agentproto.CollectionWindow(tc.size, tc.tail)
		if ok != tc.valid || ok && (r.Length != tc.length || r.Offset != tc.offset || r.Length+r.Offset != tc.size) {
			t.Fatal("bad tail arithmetic")
		}
	}
}
