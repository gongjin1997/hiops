package software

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

func (s SystemdController) start(ctx context.Context, unit string) error {
	_, err := s.call(ctx, "start", "--", unit)
	return err
}

func (s SystemdController) reload(ctx context.Context, unit string) error {
	_, err := s.call(ctx, "reload", "--", unit)
	return err
}

// HasServicePolicies reports whether the services file registers any unit. Only then does
// the node poll for the local service actions (status, start, reload, stop) queued from the
// nodes page: without a policy it could only fail them, and every claim takes the
// environment's agent lock on the server.
func (a *Manager) HasServicePolicies() bool {
	return len(a.Policies()) > 0
}

// applyLifecycle controls a local service selected by its installed policy.
// Request values cannot select a systemd unit or supply command arguments.
func (a *Manager) ApplyLifecycle(ctx context.Context, application, environment, action string) (string, error) {
	policy, ok := a.Policies()[ServiceKey{application, environment}]
	if !ok {
		return "", errors.New("本地未登记该应用和环境的服务策略")
	}
	ctx, cancel := context.WithTimeout(ctx, policy.restartTimeout())
	defer cancel()
	state, err := a.Units.state(ctx, policy.Unit)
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
		err = a.Units.stop(ctx, policy.Unit)
	} else {
		control, ok := a.Units.(lifecycleController)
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
		last, err := a.Units.state(ctx, policy.Unit)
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
