package install

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func ModelInstallBinding(env, app string) string {
	return contract.ModelInstallPrefix + contract.ResourceNetworkID(env, app)
}

func (s Service) CanInstallModelNode(ctx context.Context, tx *sql.Tx, app, actor, action string) (bool, error) {
	b := s.IACInstallMinion
	if b.AuthorizeModel == nil || b.AdmitModel == nil || b.Observe == nil || s.ParameterEnvironment == "" || s.ParameterApp != app {
		return false, nil
	}
	return b.AuthorizeModel(ctx, tx, s.ParameterEnvironment, app, actor, action)
}

func DeploymentInstallSpec(step contract.Document) (contract.ModelInstallSpec, error) {
	spec := contract.ModelInstallSpec{Master: step.String("masterIp"), Address: step.String("minionIp"), Name: step.String("minionHostName"), Output: step.String("outParam")}
	if err := ValidateInstallTarget(spec, true); err != nil {
		return spec, err
	}
	n := len(utf16.Encode([]rune(spec.Output)))
	if n < 2 || n > 32 || strings.TrimSpace(spec.Output) != spec.Output || strings.ContainsFunc(spec.Output, unicode.IsControl) {
		return spec, contract.ModelError("安装步骤的输出参数名须为 2 至 32 个字符")
	}
	if step["timeOut"] != nil {
		t, err := strconv.Atoi(step.String("timeOut"))
		if err != nil || t < 0 || t > 604800 {
			return spec, contract.ModelError("安装步骤的超时秒数无效")
		}
		if t == 0 {
			t = contract.OriginalControlTimeout
		}
		spec.Timeout = t
	}
	return spec, nil
}

func ValidateInstallTarget(spec contract.ModelInstallSpec, expressions bool) error {
	for _, field := range []struct {
		name, value string
		valid       func(string) bool
	}{
		{"masterIp", spec.Master, ValidInstallMinionIP}, {"minionIp", spec.Address, ValidInstallMinionIP},
		{"minionHostName", spec.Name, func(v string) bool { return len(v) <= 253 && InstallMinionHostName.MatchString(v) }},
	} {
		if field.value == "" || len(field.value) > 512 {
			return contract.ModelError("模型节点安装字段缺失或过长 " + field.name)
		}
		if expressions && runconfig.ControlVariable.MatchString(field.value) {
			continue
		}
		if !field.valid(field.value) {
			return contract.ModelError("模型节点安装字段无效 " + field.name)
		}
	}
	return nil
}

func ModelInstallDuration(step contract.ModelInstallSpec, job contract.Document) time.Duration {
	seconds := step.Timeout
	if seconds == 0 {
		seconds, _ = strconv.Atoi(job.String("timeOut"))
	}
	if seconds < 1 || seconds > 604800 {
		seconds = contract.OriginalControlTimeout
	}
	return time.Duration(seconds) * time.Second
}

func InstallBusinessFailure(err error) bool {
	var rejected contract.IACInstallRejection
	var invalid contract.ModelError
	return errors.As(err, &rejected) || errors.As(err, &invalid)
}
