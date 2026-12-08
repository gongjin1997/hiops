package node

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestSaltErrorKeywordsAndFastFail(t *testing.T) {
	t.Cleanup(func() { ConfigureSaltErrorKeywords("") })

	for _, phrase := range DefaultSaltErrorKeywords {
		if !HasSaltErrorKeyword("salt minion reported: " + phrase + " on /opt/hiops/files/app.cfg") {
			t.Fatalf("default Salt error keyword not matched: %q", phrase)
		}
	}
	if HasSaltErrorKeyword("File /opt/hiops/files/app.cfg updated successfully") {
		t.Fatal("benign Salt reply falsely matched error keyword")
	}

	// Verify explicitSaltFileAttributeFailure fails fast on shipped keywords beyond "error:"
	for _, msg := range []string{
		"Permission denied: /opt/hiops/files/app.cfg",
		"No such file or directory",
		"Not a directory",
		"cannot access '/opt/hiops/files/app.cfg'",
		"command not found",
		"false",
	} {
		raw, _ := json.Marshal(map[string]string{"minion-1": msg})
		env := saltFileEnvelope{Return: []json.RawMessage{raw}}
		if !explicitSaltFileAttributeFailure(http.StatusOK, env, "minion-1") {
			t.Fatalf("attribute failure did not fast-fail on %q", msg)
		}
	}

	ConfigureSaltErrorKeywords("custom fatal marker,  transient-fail  ")
	if !HasSaltErrorKeyword("CUSTOM FATAL MARKER occurred") || HasSaltErrorKeyword("permission denied") {
		t.Fatal("custom HIOPS_EXEC_SALT_ERROR_KEYWORDS override did not apply cleanly")
	}
	ConfigureSaltErrorKeywords("")
	if !HasSaltErrorKeyword("permission denied") {
		t.Fatal("resetting Salt error keywords did not restore defaults")
	}
}
