package agentproto_test

import (
	"hiops/internal/agentproto"
	"reflect"
	"testing"
	"testing/fstest"
)

func TestLocalInventoryReadsOnlyFixedFields(t *testing.T) {
	proc := fstest.MapFS{
		"1/comm":    {Data: []byte("fixture-worker\n")},
		"1/cmdline": {Data: []byte("fixture-argument-must-not-appear")},
		"7/comm":    {Data: []byte("fixture-worker\n")},
		"9/comm":    {Data: []byte("health-daemon\n")},
		"sys/comm":  {Data: []byte("not-a-process\n")},
		"meminfo":   {Data: []byte("MemTotal: 524288 kB\n")},
	}
	if got := agentproto.LocalProcessesForTest(proc); !reflect.DeepEqual(got, []string{"fixture-worker", "health-daemon"}) {
		t.Fatalf("process names: %v", got)
	}
	if got := agentproto.LocalMemoryForTest(proc); got != 536870912 {
		t.Fatalf("memory bytes = %d", got)
	}
	etc := fstest.MapFS{
		"passwd": {Data: []byte("fixture:x:1234:2345:discarded comment:/home/fixture:/bin/false\ninvalid:x:abc:1234::/:/bin/false\n")},
	}
	if got := agentproto.LocalAccountsForTest(etc); !reflect.DeepEqual(got, []agentproto.HostAccount{{Name: "fixture", UID: 1234, GID: 2345, Home: "/home/fixture"}}) {
		t.Fatalf("local accounts: %v", got)
	}
}
