package software

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

var errInstalledServiceBinding = errors.New("无法确认固定服务使用当前安装")

type installedServiceController interface {
	unitController
	start(context.Context, string) error
	installedState(context.Context, string, string) (installedUnitState, error)
	resetFailed(context.Context, string) error
}

// HasServicePolicies reports whether the node has any local service policy, so node
// lifecycle actions can be run against it.
func (a *agent) HasServicePolicies() bool { return len(a.Services) > 0 }

func (a *agent) HasInstalledServicePolicies() bool {
	for _, policy := range a.Services {
		if policy.Package != nil && len(SoftwareExecutablePaths(policy.Package.Format)) != 0 {
			return true
		}
	}
	return false
}

func validInstalledWork(item *agentproto.LifecycleWork) bool {
	installation := item.Installed
	if installation == nil || !transport.LowercaseDigest(item.Lease) || !transport.ApplicationPattern.MatchString(item.Application) || !transport.SafeComponent(item.Environment, 80) ||
		!safeInstallKey(installation.TaskID) || !transport.SafeComponent(installation.ReleaseID, 128) ||
		!transport.LowercaseDigest(installation.ArtifactSHA256) || !transport.LowercaseDigest(installation.ConfigSHA256) ||
		len(SoftwareExecutablePaths(installation.PackageFormat)) == 0 {
		return false
	}
	return agentproto.ValidInstalledServiceAction(item.Action)
}

func (a *agent) ApplyInstalledService(ctx context.Context, item *agentproto.LifecycleWork) agentproto.LifecycleResult {
	out := agentproto.LifecycleResult{Lease: item.Lease, Health: agentproto.HealthUnknown}
	fail := func(reason string) agentproto.LifecycleResult {
		out.Reason = reason
		return out
	}

	policy, ok := a.Services[serviceKey{item.Application, item.Environment}]
	if !ok || policy.Package == nil || policy.Package.Format != item.Installed.PackageFormat {
		return fail(agentproto.ReasonPolicyUnavailable)
	}
	executable, err := a.verifyInstalledService(policy, item.Installed)
	if err != nil {
		return fail(agentproto.ReasonInstallationChanged)
	}
	controller, ok := a.Units.(installedServiceController)
	if !ok {
		return fail(agentproto.ReasonServiceUnavailable)
	}

	env := filepath.Join(a.Opts.Root, policy.Application, policy.Environment)
	readState := func(ctx context.Context) (installedUnitState, error) {
		state, err := controller.installedState(ctx, policy.Unit, executable)
		if err != nil {
			return installedUnitState{}, err
		}
		if key, err := CurrentInstallKey(env); err != nil || key != item.Installed.TaskID {
			return installedUnitState{}, errInstalledServiceBinding
		}
		return state, nil
	}
	before, err := readState(ctx)
	if err != nil {
		return fail(agentproto.ReasonServiceUnavailable)
	}
	out.State, out.Health = before.state, installedStateHealth(before.state)
	if item.Action == "status" && before.state != "active" {
		out.Success = true
		return out
	}
	if item.Action == "stop" && before.state == "inactive" {
		out.Success = true
		return out
	}
	if item.Action == "stop" && before.state == "failed" {
		return fail(agentproto.ReasonServiceUnavailable)
	}

	dispatched := item.Action == "restart" || (item.Action == "start" && before.state != "active")
	if item.Action == "stop" || dispatched {
		action, cancel := context.WithTimeout(ctx, policy.restartTimeout())
		defer cancel()
		if action.Err() != nil {
			out.State, out.Health = "", agentproto.HealthUnknown
			return fail(agentproto.ReasonServiceUnavailable)
		}
		switch item.Action {
		case "stop":
			return stopInstalledService(action, controller, policy, before, readState, item.Lease)
		case "start":
			err = controller.start(action, policy.Unit)
		case "restart":
			err = controller.Restart(action, policy.Unit)
		}
		cancel()
		if err != nil {
			return UnconfirmedInstalledService(item.Lease)
		}
	}

	health, cancel := context.WithTimeout(ctx, policy.healthTimeout())
	defer cancel()
	client, authorization, err := a.HealthProbeClient(policy)
	if err != nil {
		client = nil
	}
	if item.Action == "status" {
		ready := client != nil && probeServiceHealth(health, client, policy, authorization)
		// Refresh the process state after the HTTP request in case the service exited.
		state, err := readState(ctx)
		if err != nil {
			out.State, out.Health = "", agentproto.HealthUnknown
			return fail(agentproto.ReasonServiceUnavailable)
		}
		out.State, out.Health, out.Success = state.state, installedStateHealth(state.state), true
		if state.state == "active" {
			out.Health, out.Reason = installedHealthResult(ready)
		}
		return out
	}

	for {
		ready := client != nil && probeServiceHealth(health, client, policy, authorization)
		state, err := readState(health)
		if err == nil && state.state == "active" && ready {
			out.State, out.Health, out.Success = state.state, agentproto.HealthHealthy, true
			return out
		}
		if client == nil || !waitForServiceHealth(health) {
			break
		}
	}

	// A healthy process and a completed systemd action are independent
	// observations. Preserve a reliably observed process state on health failure.
	if state, err := readState(ctx); err == nil {
		out.State, out.Health = state.state, installedStateHealth(state.state)
		if state.state == "active" {
			out.Health = agentproto.HealthUnhealthy
			return fail(agentproto.ReasonHealthCheckFailed)
		}
		if out.Health == agentproto.HealthNotRunning {
			return fail(agentproto.ReasonServiceUnavailable)
		}
	}
	if dispatched {
		return UnconfirmedInstalledService(item.Lease)
	}
	out.State, out.Health = "", agentproto.HealthUnknown
	return fail(agentproto.ReasonServiceUnavailable)
}

func stopInstalledService(ctx context.Context, controller installedServiceController, policy servicePolicy, before installedUnitState,
	observe func(context.Context) (installedUnitState, error), lease string) agentproto.LifecycleResult {
	stopped := controller.stop(ctx, policy.Unit) == nil
	for {
		after, err := observe(ctx)
		if err == nil {
			switch after.state {
			case "inactive":
				return agentproto.LifecycleResult{Lease: lease, State: "inactive", Health: agentproto.HealthNotRunning, Success: true}
			case "failed":
				if stopped && policy.Package.Format == softwareElasticTar && after.elasticShutdownOf(before) {
					stopped = false
					// The vendor launcher may exit with 128+SIGTERM after a
					// successful graceful stop if the unit predates SuccessExitStatus=143.
					_ = controller.resetFailed(ctx, policy.Unit)
					continue
				}
				return agentproto.LifecycleResult{Lease: lease, State: "failed", Health: agentproto.HealthNotRunning, Reason: agentproto.ReasonServiceUnavailable}
			}
		}
		if !stopped || !waitForServiceHealth(ctx) {
			return UnconfirmedInstalledService(lease)
		}
	}
}

type installedUnitState struct {
	state, result        string
	mainPID, exitPID     string
	exitCode, exitStatus string
}

func (state installedUnitState) elasticShutdownOf(before installedUnitState) bool {
	pid, err := strconv.Atoi(before.mainPID)
	return before.state == "active" && err == nil && pid > 0 && state.exitPID == before.mainPID &&
		state.mainPID == "0" && state.result == "exit-code" && state.exitCode == "1" && state.exitStatus == "143"
}

func installedStateHealth(state string) string {
	switch state {
	case "inactive", "failed":
		return agentproto.HealthNotRunning
	default:
		return agentproto.HealthUnknown
	}
}

func installedHealthResult(ready bool) (string, string) {
	if ready {
		return agentproto.HealthHealthy, ""
	}
	return agentproto.HealthUnhealthy, agentproto.ReasonHealthCheckFailed
}

func UnconfirmedInstalledService(lease string) agentproto.LifecycleResult {
	return agentproto.LifecycleResult{Lease: lease, Health: agentproto.HealthUnknown, Reason: agentproto.ReasonActionUnconfirmed, Uncertain: true}
}

func (a *agent) verifyInstalledService(policy servicePolicy, installation *agentproto.LifecycleInstallation) (string, error) {
	env := filepath.Join(a.Opts.Root, policy.Application, policy.Environment)
	dir := filepath.Join(env, "versions", installation.TaskID)
	receiptPath := filepath.Join(env, activationOutcomesName, installation.TaskID+".json")
	for _, path := range []string{filepath.Join(dir, "manifest.json"), receiptPath} {
		if !trustedInstalledPath(a.Opts.Root, path) {
			return "", errInstalledServiceBinding
		}
	}
	if key, err := CurrentInstallKey(env); err != nil || key != installation.TaskID {
		return "", errInstalledServiceBinding
	}
	data, err := versionManifest(dir)
	if err != nil || data.TaskID != installation.TaskID || data.ReleaseID != installation.ReleaseID ||
		data.ArtifactSHA != installation.ArtifactSHA256 || data.ConfigSHA != installation.ConfigSHA256 ||
		data.PackageFormat != installation.PackageFormat {
		return "", errInstalledServiceBinding
	}
	receipt, err := readActivationReceipt(env, data)
	if err != nil || receipt.Result.Status != "succeeded" || receipt.Policy != PolicyHash(policy) {
		return "", errInstalledServiceBinding
	}
	for _, name := range []string{"payload", "config"} {
		if !trustedInstalledPath(a.Opts.Root, filepath.Join(dir, name)) {
			return "", errInstalledServiceBinding
		}
	}
	executables := SoftwareExecutablePaths(data.PackageFormat)
	for _, name := range executables {
		if !trustedInstalledPath(a.Opts.Root, filepath.Join(dir, "software", name)) {
			return "", errInstalledServiceBinding
		}
	}
	if data.PackageFormat == softwareElasticTar && (!trustedInstalledPath(a.Opts.Root, elasticConfigurationPath(dir)) ||
		!trustedInstalledPath(a.Opts.Root, filepath.Join(dir, "software.json"))) {
		return "", errInstalledServiceBinding
	}
	if err := verifyVersionFiles(dir, data); err != nil {
		return "", errInstalledServiceBinding
	}
	if data.PackageFormat == softwareExecutable {
		// The installed ELF is a copy of the uploaded payload. Confirm its digest
		// directly against the release identity rather than trusting an editable receipt.
		program := filepath.Join(dir, "software", executables[0])
		info, err := os.Lstat(program)
		if err != nil || info.Mode().Perm()&0111 == 0 || verifyFileDigest(program, data.Size, data.ArtifactSHA) != nil {
			return "", errInstalledServiceBinding
		}
	} else if err := VerifySoftwarePackage(dir, policy.Package); err != nil {
		// For Elasticsearch, the payload is the small archive descriptor. The
		// installed entry points are verified through the existing receipt without
		// fetching or rehashing the vendor archive.
		return "", errInstalledServiceBinding
	}
	if key, err := CurrentInstallKey(env); err != nil || key != installation.TaskID {
		return "", errInstalledServiceBinding
	}
	return filepath.Join(env, "current", "software", executables[0]), nil
}

func trustedInstalledPath(root, path string) bool {
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil || !trustedSoftwareFile(info) ||
			current == path && !info.Mode().IsRegular() || current != path && !info.IsDir() {
			return false
		}
		if current == root {
			return true
		}
		if current == filepath.Dir(current) {
			return false
		}
	}
}

func (s systemdController) resetFailed(ctx context.Context, unit string) error {
	_, err := s.call(ctx, "reset-failed", "--", unit)
	return err
}

func (s systemdController) installedState(ctx context.Context, unit, executable string) (installedUnitState, error) {
	check, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	output, err := s.call(check, "show", "--all",
		"--property=Id,LoadState,ActiveState,ExecStart,FragmentPath,DropInPaths,NeedDaemonReload,RootDirectory,RootImage,"+
			"MainPID,Result,ExecMainPID,ExecMainCode,ExecMainStatus",
		"--", unit)
	if err != nil {
		return installedUnitState{}, errInstalledServiceBinding
	}
	values := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return installedUnitState{}, errInstalledServiceBinding
		}
		if _, duplicate := values[key]; duplicate {
			return installedUnitState{}, errInstalledServiceBinding
		}
		values[key] = value
	}
	start := values["ExecStart"]
	if values["Id"] != unit || values["LoadState"] != "loaded" || !agentproto.ValidLifecycleState("status", values["ActiveState"]) ||
		values["NeedDaemonReload"] != "no" || values["RootDirectory"] != "" || values["RootImage"] != "" ||
		!strings.HasPrefix(start, "{ path="+executable+" ; argv[]=") || strings.Count(start, "{ path=") != 1 {
		return installedUnitState{}, errInstalledServiceBinding
	}
	for _, path := range append([]string{values["FragmentPath"]}, strings.Fields(values["DropInPaths"])...) {
		if !trustedUnitFile(path) {
			return installedUnitState{}, errInstalledServiceBinding
		}
	}
	return installedUnitState{
		state: values["ActiveState"], result: values["Result"], mainPID: values["MainPID"],
		exitPID: values["ExecMainPID"], exitCode: values["ExecMainCode"], exitStatus: values["ExecMainStatus"],
	}, nil
}

func trustedUnitFile(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	// Follow each trusted link separately, including systemctl link paths, so
	// both the registered path and the link target pass the ownership checks.
	for links := 0; links < 40; links++ {
		parent := string(filepath.Separator)
		remaining := strings.TrimPrefix(path, parent)
		protected := false
		for remaining != "" {
			component, rest, _ := strings.Cut(remaining, string(filepath.Separator))
			current := filepath.Join(parent, component)
			info, err := os.Lstat(current)
			if err != nil {
				return false
			}
			owner, ok := info.Sys().(*syscall.Stat_t)
			if !ok || owner.Uid != 0 && owner.Uid != uint32(os.Geteuid()) {
				return false
			}
			if info.Mode()&os.ModeSymlink != 0 {
				target, err := os.Readlink(current)
				if err != nil || filepath.Clean(target) != target {
					return false
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(parent, target)
				}
				path = filepath.Join(target, rest)
				break
			}
			if rest == "" {
				return info.Mode().IsRegular() && info.Mode().Perm()&0022 == 0
			}
			mode := info.Mode()
			if !info.IsDir() || !protected && mode.Perm()&0022 != 0 && mode&os.ModeSticky == 0 {
				return false
			}
			// Entries under a private directory cannot be changed by other users,
			// including when a nested directory itself is group writable.
			protected = protected || mode.Perm()&0011 == 0
			parent, remaining = current, rest
		}
	}
	return false
}
