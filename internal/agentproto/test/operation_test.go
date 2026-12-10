package agentproto_test

import (
	"hiops/internal/agentproto"
	"strings"
	"testing"
)

func TestIACScriptReceiptEqualityAndValidation(t *testing.T) {
	digest := strings.Repeat("a", 64)
	zero, otherZero, nonzero := 0, 0, 2
	first := agentproto.OperationResult{Success: true, Message: "retained", IACScript: &agentproto.IACScriptResult{Digest: digest, User: "operator", ExitCode: &zero, Outputs: map[string]string{"A": "", "B": "multiline\n"}}}
	second := agentproto.OperationResult{Success: true, Message: "retained", IACScript: &agentproto.IACScriptResult{Digest: digest, User: "operator", ExitCode: &otherZero, Outputs: map[string]string{"B": "multiline\n", "A": ""}}}
	if !first.Equal(second) || !first.IACScript.ValidFor(digest, "operator", []string{"A", "B"}, true) {
		t.Fatal("equivalent successful receipts failed comparison")
	}
	second.IACScript.ExitCode = &nonzero
	if first.Equal(second) || second.IACScript.ValidFor(digest, "operator", []string{"A", "B"}, true) || second.IACScript.ValidFor(digest, "operator", []string{"A", "B"}, false) {
		t.Fatal("a copied success or failure accepted mismatched exit status/output")
	}
	second.IACScript.Outputs = nil
	if !second.IACScript.ValidFor(digest, "operator", []string{"B"}, false) {
		t.Fatal("failed receipt with a real exit code was rejected")
	}
	second.IACScript.ExitCode = nil
	if !second.IACScript.ValidFor(digest, "operator", []string{"B"}, false) || second.IACScript.ValidFor(digest, "operator", nil, true) {
		t.Fatal("missing actual exit code accepted success or prohibited known failure")
	}
}
