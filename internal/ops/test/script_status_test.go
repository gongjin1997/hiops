package ops_test

import (
	"testing"

	"hiops/internal/ops"
)

func TestNormalizeScriptStatusAndLabels(t *testing.T) {
	cases := []struct {
		raw   string
		want  string
		label string
	}{
		{"", ops.ScriptStatusUnconfirmed, "未确认"},
		{"   ", ops.ScriptStatusUnconfirmed, "未确认"},
		{"unknown-legacy-value", ops.ScriptStatusUnconfirmed, "未确认"},
		{"draft", ops.ScriptStatusDraft, "草稿"},
		{"DRAFT", ops.ScriptStatusDraft, "草稿"},
		{"pending_approval", ops.ScriptStatusPendingApproval, "待审批"},
		{"approved", ops.ScriptStatusApproved, "已批准"},
		{"APPROVED", ops.ScriptStatusApproved, "已批准"},
		{"revoked", ops.ScriptStatusRevoked, "已撤销"},
		{"unconfirmed", ops.ScriptStatusUnconfirmed, "未确认"},
	}
	for _, tc := range cases {
		got := ops.NormalizeScriptStatus(tc.raw)
		if got != tc.want {
			t.Errorf("NormalizeScriptStatus(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if lbl := ops.ScriptStatusLabel(got); lbl != tc.label {
			t.Errorf("ScriptStatusLabel(%q) = %q, want %q", got, lbl, tc.label)
		}
	}
}
