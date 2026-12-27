package agentproto_test

import (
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
