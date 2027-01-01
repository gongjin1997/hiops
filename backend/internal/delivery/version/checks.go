package version

import (
	"errors"
	"fmt"
	"strings"

	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/ops/scriptread"
)

func (c CheckSpec) AppliesTo(target string) bool {
	return c.TargetKind == "" || c.TargetKind == target
}

// 引入和执行使用相同的等待、重试和超时策略。给节点领取和回传留出时间。
func (c CheckSpec) StepPolicy() execution.StepPolicy {
	return execution.StepPolicy{
		RetryCount: c.Retries, RetryIntervalSeconds: c.IntervalSeconds, StartAfterSeconds: c.StartupWaitSec,
		TimeoutSeconds: c.TimeoutSeconds + 30, OnFailure: execution.OnFailureContinue,
		FailureTolerancePercent: 100, CancelOthersOnFailure: new(false),
	}
}

func (c *CheckSpec) normalize(mode string) error {
	c.Name = strings.TrimSpace(c.Name)
	c.Kind = strings.ToLower(strings.TrimSpace(c.Kind))
	c.TargetKind = strings.ToLower(strings.TrimSpace(c.TargetKind))
	c.Execution = strings.ToLower(strings.TrimSpace(c.Execution))
	c.Target = strings.TrimSpace(c.Target)
	if c.Name == "" {
		return errors.New("请填写检查名称")
	}
	if c.TargetKind != "" && (mode != "dual" || c.TargetKind != "host" && c.TargetKind != "container") {
		return errors.New("仅双模式服务可用 targetKind 指定 host 或 container")
	}
	side, only := "platform", ""
	switch c.Kind {
	case "process", "script":
		side, only = "node", "host"
	case "workload":
		only = "container"
	case "connection":
		only = "database"
		if c.Target != "" {
			return errors.New("连接检查使用部署规划里的数据库，无需填写 target")
		}
	case "http", "tcp":
		if c.Execution == "node" {
			side, only = "node", "host"
		}
		if c.Kind == "http" && mode == "database" {
			return errors.New("数据库仅支持 connection 和 tcp 检查")
		}
	default:
		return errors.New("检查类型应为 http、tcp、process、script、workload 或 connection")
	}
	if c.Execution != "" && c.Execution != side {
		return fmt.Errorf("%s 检查应由 %s 执行", c.Kind, side)
	}
	c.Execution = side
	if c.Target == "" && c.Kind != "connection" && c.Kind != "workload" {
		return errors.New("请填写检查目标 target")
	}
	if c.Kind != "http" && (c.ExpectedCode != 0 || c.ExpectedContent != "") ||
		c.ExpectedCode != 0 && (c.ExpectedCode < 100 || c.ExpectedCode > 599) {
		return errors.New("仅 HTTP 检查可设置期望响应内容和状态码（100 到 599）")
	}
	if c.TimeoutSeconds < 0 || side == "node" && c.TimeoutSeconds > 120 {
		return errors.New("超时不能为负，节点检查最多 120 秒")
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = 10
		if side == "node" {
			c.TimeoutSeconds = 15
		}
	}
	if c.Kind == "http" && c.ExpectedCode == 0 {
		c.ExpectedCode = 200
	}
	if c.Retries > 0 && c.IntervalSeconds == 0 {
		c.IntervalSeconds = int(c.StepPolicy().EffectiveRetryInterval().Seconds())
	}
	var fields httpx.FieldErrors
	c.StepPolicy().CheckFields(fields.Add)
	if fields.Any() {
		return errors.New(fields.List()[0].Message)
	}
	for key := range parameterKeys([]byte(c.Target)) {
		if !scriptread.IsPlatformParam(key) {
			continue
		}
		if only == "container" || key == "HIOPS_FROM_VERSION" || key == "HIOPS_ARTIFACT_DIR" {
			return fmt.Errorf("检查地址不能使用 %s", key)
		}
		only = "host"
	}
	if only != "" {
		if mode == "dual" && only != "database" && c.AppliesTo(only) {
			c.TargetKind = only
		} else if mode != only {
			return fmt.Errorf("%s 检查只适用于 %s，请核对部署方式", c.Kind, only)
		}
	}
	return nil
}

// 产品模板也可定义服务参数，待模板合并后再校验检查目标。
func (m *ManifestV2) validateCheckTargets() error {
	for _, svc := range m.Services {
		visible := map[string]map[string]ParamDefinition{}
		for _, check := range svc.Checks {
			for key := range parameterKeys([]byte(check.Target)) {
				if scriptread.IsPlatformParam(key) {
					continue
				}
				for _, kind := range []string{"host", "container", "database", "external"} {
					if !svc.Supports(kind) || !check.AppliesTo(kind) {
						continue
					}
					if visible[kind] == nil {
						visible[kind] = serviceParameters(m.Parameters, svc.Name, kind)
					}
					def, ok := visible[kind][key]
					if !ok || def.IsSensitive() {
						return httpx.Rejection(fmt.Sprintf("服务 %s 的检查 %s 在 %s 目标只能使用已声明的普通参数，请核对 %s", svc.Name, check.Name, kind, key))
					}
				}
			}
		}
	}
	return nil
}
