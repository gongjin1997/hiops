package agentproto_test

import (
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/agentproto"
)

func TestCollectionScopeAndWire(t *testing.T) {
	root := agentproto.CollectionRoot
	if !agentproto.ValidCollectionUser("sample-user") || !agentproto.ValidCollectionPath(root+"/collect/report.txt") {
		t.Fatal("valid scope denied")
	}
	for _, user := range []string{"", "0", "root", " sample-user", "sample/user", "sample-user\n", strings.Repeat("x", 65)} {
		if agentproto.ValidCollectionUser(user) {
			t.Fatal("invalid service identity accepted")
		}
	}
	for _, bad := range []string{"", "/", root, root + "/", root + "2/sample", root + "//sample", root + "/../sample", root + "/.cache/x", root + "/x/./y", root + "/x\\y", root + "/%2e%2e/x", root + "/[abc]", root + "/x\n", root + "/x\xff", root + "/x\x00y"} {
		if agentproto.ValidCollectionPath(bad) {
			t.Fatal("invalid virtual path accepted")
		}
	}
	fields := [5]string{"target", "app", "zone", "user", root + "/collect/report.txt"}
	bind := func(s [5]string) string { return agentproto.CollectionBinding(s[0], s[1], s[2], s[3], s[4]) }
	base := bind(fields)
	for i := range fields {
		other := fields
		other[i] += "-different"
		if bind(other) == base {
			t.Fatalf("field %d missing from binding", i)
		}
	}
	old, err := json.Marshal(agentproto.OperationHeartbeatResponse{Status: "running"})
	if err != nil || string(old) != `{"status":"running"}` {
		t.Fatal("ordinary heartbeat wire changed")
	}
}
