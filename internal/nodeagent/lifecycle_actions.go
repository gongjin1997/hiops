package nodeagent

import (
	"context"
	"errors"
	"time"
)

var errLifecycleUncertain = errors.New("本地服务动作结果未确认")

type lifecycleController interface {
	start(context.Context, string) error
	reload(context.Context, string) error
}

func (s systemdController) start(ctx context.Context, unit string) error {
	_, err := s.call(ctx, "start", "--", unit)
	return err
}

func (s systemdController) reload(ctx context.Context, unit string) error {
	_, err := s.call(ctx, "reload", "--", unit)
	return err
}

// applyLifecycle controls a local service selected by its installed policy.
// Request values cannot select a systemd unit or supply command arguments.
func (a *agent) applyLifecycle(ctx context.Context, application, environment, action string) (string, error) {
	policy, ok := a.services[serviceKey{application, environment}]
	if !ok {
		return "", errors.New("本地未登记该应用和环境的服务策略")
	}
	ctx, cancel := context.WithTimeout(ctx, policy.restartTimeout())
	defer cancel()
	state, err := a.units.state(ctx, policy.Unit)
	if err != nil {
		return "", err
	}
	switch action {
	case "status":
		return state, nil
	case "start", "stop", "reload":
	default:
		return "", errors.New("本地服务动作无效")
	}
	if action == "start" && state == "active" || action == "stop" && state == "inactive" {
		return state, nil
	}
	if action == "stop" {
		err = a.units.stop(ctx, policy.Unit)
	} else {
		control, ok := a.units.(lifecycleController)
		if !ok {
			return "", errors.New("本地服务控制器未启用该动作")
		}
		if action == "start" {
			err = control.start(ctx, policy.Unit)
		} else {
			if state != "active" {
				return state, errors.New("仅运行中的本地服务可以重载")
			}
			err = control.reload(ctx, policy.Unit)
		}
	}
	if err != nil {
		return "", errLifecycleUncertain
	}
	wanted := "active"
	if action == "stop" {
		wanted = "inactive"
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		last, err := a.units.state(ctx, policy.Unit)
		if err == nil && last == wanted {
			return last, nil
		}
		select {
		case <-ctx.Done():
			return "", errLifecycleUncertain
		case <-ticker.C:
		}
	}
}
