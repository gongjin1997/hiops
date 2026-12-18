package channelinput

import (
	"fmt"
	"strings"
)

// EvaluateTestable checks whether a saved notification channel can accept a
// test send. Only enabled, supported channels with complete connection config
// (HasURL for Webhook/robots/SMTP) are testable.
func EvaluateTestable(state State) Availability {
	kind := strings.ToLower(strings.TrimSpace(state.Kind))
	if kind != KindWebhook && kind != KindSMTP && RobotHost(kind) == "" {
		return Availability{
			Available: false,
			Code:      CodeKindUnsupported,
			Reason:    "该渠道方式暂未开放",
		}
	}
	if !state.Enabled {
		return Availability{
			Available: false,
			Code:      CodeDisabled,
			Reason:    "渠道已停用",
		}
	}
	if !state.HasURL {
		reason := "渠道未配置有效接收地址"
		if kind == KindSMTP {
			reason = "邮件渠道未配置完整服务器与收发件地址"
		}
		return Availability{
			Available: false,
			Code:      CodeIncompleteConfig,
			Reason:    reason,
		}
	}
	return Availability{Available: true}
}

// EvaluateAvailability checks whether a saved notification channel is usable
// for the requested purpose (alert or task).
func EvaluateAvailability(state State, purpose string) Availability {
	if avail := EvaluateTestable(state); !avail.Available {
		return avail
	}
	want := strings.ToLower(strings.TrimSpace(purpose))
	if want != PurposeAlert && want != PurposeTask {
		return Availability{
			Available: false,
			Code:      CodePurposeMismatch,
			Reason:    "渠道未开启当前用途",
		}
	}
	for _, item := range state.Purposes {
		if strings.ToLower(strings.TrimSpace(item)) == want {
			return Availability{Available: true}
		}
	}
	return Availability{
		Available: false,
		Code:      CodePurposeMismatch,
		Reason:    "渠道未开启当前用途",
	}
}

// Err returns nil when the channel is available, or an error wrapping
// ErrChannelUnavailable otherwise.
func (a Availability) Err() error {
	if a.Available {
		return nil
	}
	if a.Reason == "" {
		return ErrChannelUnavailable
	}
	return fmt.Errorf("%w: %s", ErrChannelUnavailable, a.Reason)
}
