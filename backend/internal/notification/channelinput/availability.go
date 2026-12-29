package channelinput

import "strings"

// TestIssue returns the reason a saved channel cannot send a test.
// A test does not require enabling business notifications.
func (s State) TestIssue() string {
	kind := strings.ToLower(strings.TrimSpace(s.Kind))
	switch {
	case kind != KindWebhook && kind != KindSMTP && RobotHost(kind) == "":
		return "该渠道方式暂未开放"
	case !s.Enabled:
		return "渠道已停用"
	case !s.HasURL && kind == KindSMTP:
		return "邮件渠道未配置完整服务器与收发件地址"
	case !s.HasURL:
		return "渠道未配置有效接收地址"
	default:
		return ""
	}
}

// CanSend requires a working channel and an enabled business purpose.
func (s State) CanSend(purpose string) bool {
	want, err := ParsePurpose(purpose)
	if err != nil || s.TestIssue() != "" {
		return false
	}
	for _, item := range s.Purposes {
		if strings.ToLower(strings.TrimSpace(item)) == want {
			return true
		}
	}
	return false
}
