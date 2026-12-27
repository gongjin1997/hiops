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
		{"", ops.ScriptStatusUnconfirmed, "待确认（升级前登记）"},
		{"   ", ops.ScriptStatusUnconfirmed, "待确认（升级前登记）"},
		{"unknown-legacy-value", ops.ScriptStatusUnconfirmed, "待确认（升级前登记）"},
		{"draft", ops.ScriptStatusDraft, "草稿"},
		{"DRAFT", ops.ScriptStatusDraft, "草稿"},
		{"pending_approval", ops.ScriptStatusPendingApproval, "待批准"},
		{"approved", ops.ScriptStatusApproved, "已登记"},
		{"APPROVED", ops.ScriptStatusApproved, "已登记"},
		{"revoked", ops.ScriptStatusRevoked, "已撤销"},
		{"disabled", ops.ScriptStatusRevoked, "已撤销"},
		{"unconfirmed", ops.ScriptStatusUnconfirmed, "待确认（升级前登记）"},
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
