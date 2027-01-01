package agentproto_test

import (
	"encoding/json"
	"testing"

	"hiops/internal/agentproto"
)

// A node repeats a receipt until the platform confirms it. The repeat is
// accepted only when every value is the same, also behind the pointers.
func TestOperationResultEqualComparesValues(t *testing.T) {
	receipt := func(exit, checkExit int) agentproto.OperationResult {
		return agentproto.OperationResult{Success: true, Message: "done", ExitCode: &exit,
			ServiceCheck: &agentproto.ServiceCheckResult{CheckType: "script", Verdict: agentproto.CheckVerdictPassed, ExitCode: &checkExit}}
	}
	first := receipt(0, 0)
	if !first.Equal(receipt(0, 0)) {
		t.Fatal("a repeated receipt was not recognised")
	}
	noExit, noCheck, message := receipt(0, 0), receipt(0, 0), receipt(0, 0)
	noExit.ExitCode, noCheck.ServiceCheck, message.ServiceCheck.Message = nil, nil, "other"
	for name, other := range map[string]agentproto.OperationResult{
		"exit code": receipt(2, 0), "check exit code": receipt(0, 2),
		"missing exit code": noExit, "missing check": noCheck, "check message": message,
	} {
		if first.Equal(other) || other.Equal(first) {
			t.Fatalf("receipts with a different %s compare equal", name)
		}
	}
}

func TestOperationReportRequiresEvidence(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		script bool
		want   string
	}{
		{`{}`, false, ""},
		{`{"success":null}`, false, ""},
		{`{"success":true,"canceled":true}`, false, ""},
		{`{"success":true}`, false, "success"},
		{`{"success":true,"exitCode":0}`, false, ""},
		{`{"success":true}`, true, ""},
		{`{"success":true,"exitCode":0}`, true, "success"},
		{`{"success":false,"exitCode":255}`, true, "fail"},
		{`{"success":false}`, true, "fail"},
		{`{"success":false,"canceled":true}`, true, "canceled"},
	} {
		var report agentproto.OperationReport
		if err := json.Unmarshal([]byte(tc.raw), &report); err != nil {
			t.Fatal(err)
		}
		out, ok := report.Result(tc.script)
		if ok != (tc.want != "") || ok && out.Status() != tc.want {
			t.Errorf("script=%t report=%s: %+v ok=%t want=%q", tc.script, tc.raw, out, ok, tc.want)
		}
	}
}

func TestStageAccess(t *testing.T) {
	write := agentproto.StageAccess("/work", true)
	block := agentproto.StageAccess("/work", false)
	if !agentproto.ValidStageAccess(write) || !agentproto.ValidStageAccess(block) ||
		write == block || write == agentproto.StageAccess("/other", true) {
		t.Fatal("stage report must identify the checked directory and outcome")
	}
	for _, bad := range []string{"", "writable:/work", write[1:], block + "0", write + "," + block} {
		if agentproto.ValidStageAccess(bad) {
			t.Errorf("accepted invalid report %q", bad)
		}
	}
}

func TestStageRoot(t *testing.T) {
	if !agentproto.ValidStageRoot("/var/lib/hiops/stage") {
		t.Fatal("default stage root refused")
	}
	for _, root := range []string{"", "/", "stage", "/stage/", " /stage", "/stage ", "/stage\nreplace", "/bad//name"} {
		if agentproto.ValidStageRoot(root) {
			t.Errorf("accepted %q", root)
		}
	}
}
