package ops_test

import (
	"testing"

	"hiops/internal/ops/scriptread"
)

func TestScriptStatusLabels(t *testing.T) {
	for status, want := range map[string]string{"approved": "已登记", "revoked": "已撤销", "": "未登记", "unknown": "未登记"} {
		if got := scriptread.StatusLabel(status); got != want {
			t.Errorf("ScriptStatusLabel(%q)=%q, want %q", status, got, want)
		}
	}
}
