package agentproto_test

import (
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/agentproto"
)

func TestCollectionScopeAndWire(t *testing.T) {
	root := agentproto.CollectionRoot
	// Every account collects, root included (2026-12-15).
	for _, user := range []string{"sample-user", "root", "www-data", "_svc"} {
		if !agentproto.ValidCollectionUser(user) {
			t.Fatalf("account %q denied", user)
		}
	}
	for _, user := range []string{"", "0", " sample-user", "sample/user", "sample-user\n", strings.Repeat("x", 65)} {
		if agentproto.ValidCollectionUser(user) {
			t.Fatal("malformed account name accepted")
		}
	}
	// File names are not restricted: hidden files and unusual characters are
	// ordinary names. Only the shape of one canonical path is checked.
	for _, good := range []string{root + "/collect/report.txt", root + "/.cache/x", root + "/%2e%2e/x", root + "/[abc]", root + "/gc-10:00.log", root + "/a*b?"} {
		if !agentproto.ValidCollectionPath(good) {
			t.Fatalf("file name %q denied", good)
		}
	}
	for _, bad := range []string{"", "/", root, root + "/", root + "2/sample", root + "//sample", root + "/../sample", root + "/x/./y", root + "/x\\y", root + "/x\n", root + "/x\xff", root + "/x\x00y", root + "/ x"} {
		if agentproto.ValidCollectionPath(bad) {
			t.Fatalf("malformed path %q accepted", bad)
		}
	}
	fields := [4]string{"target", "main", "user", root + "/collect/report.txt"}
	bind := func(s [4]string) string {
		return agentproto.CollectionReadBinding(s[0], s[1], s[2], s[3], &agentproto.CollectionOptions{})
	}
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

// The platform shows a node's collection failure only when it is one of the
// listed texts; anything else could carry a local path or file content.
func TestPublicCollectionFailure(t *testing.T) {
	for _, ok := range []string{agentproto.CollectionFailMissing, agentproto.CollectionFailNotFile, agentproto.CollectionFailEmpty,
		agentproto.CollectionFailTooLarge, agentproto.CollectionFailLoop, agentproto.CollectionFailUnreadable, agentproto.CollectionFailScope,
		agentproto.CollectionReadDenied("root"), agentproto.CollectionReadDenied("www-data")} {
		if !agentproto.PublicCollectionFailure(ok) {
			t.Fatalf("listed failure %q hidden", ok)
		}
	}
	for _, bad := range []string{"", "private-marker", "open /var/log/app.log: permission denied", agentproto.CollectionFailMissing + " /var/log/app.log",
		agentproto.CollectionReadDenied(""), agentproto.CollectionReadDenied("a/b"), agentproto.CollectionReadDenied("x 没有读权限 /etc/shadow"),
		agentproto.CollectionReadDenied(strings.Repeat("x", 65))} {
		if agentproto.PublicCollectionFailure(bad) {
			t.Fatalf("unlisted failure %q passed on", bad)
		}
	}
}
