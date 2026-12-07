package nodeagent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"liveops/internal/nodelifecycle"
)

var errInstalledServiceBinding = errors.New("无法确认固定服务使用当前安装")

type installedServiceController interface {
	unitController
	start(context.Context, string) error
	installedState(context.Context, string, string) (installedUnitState, error)
	resetFailed(context.Context, string) error
}

func (a *agent) hasInstalledServicePolicies() bool {
	for _, policy := range a.services {
		if policy.Package != nil && len(softwareExecutablePaths(policy.Package.Format)) != 0 {
			return true
		}
	}
	return false
}

func validInstalledWork(item *nodelifecycle.Work) bool {
	installation := item.Installed
	if installation == nil || !lowercaseDigest(item.Lease) || !applicationPattern.MatchString(item.Application) || !safeComponent(item.Environment, 80) ||
		!safeInstallKey(installation.TaskID) || !safeComponent(installation.ReleaseID, 128) ||
		!lowercaseDigest(installation.ArtifactSHA256) || !lowercaseDigest(installation.ConfigSHA256) ||
		len(softwareExecutablePaths(installation.PackageFormat)) == 0 {
		return false
	}
	return nodelifecycle.ValidInstalledAction(item.Action)
}

func (a *agent) applyInstalledService(ctx context.Context, item *nodelifecycle.Work) nodelifecycle.Result {
	out := nodelifecycle.Result{Lease: item.Lease, Health: nodelifecycle.HealthUnknown}
	fail := func(reason string) nodelifecycle.Result {
		out.Reason = reason
		return out
	}

	policy, ok := a.services[serviceKey{item.Application, item.Environment}]
	if !ok || policy.Package == nil || policy.Package.Format != item.Installed.PackageFormat {
		return fail(nodelifecycle.ReasonPolicyUnavailable)
	}
	executable, err := a.verifyInstalledService(policy, item.Installed)
	if err != nil {
		return fail(nodelifecycle.ReasonInstallationChanged)
	}
	controller, ok := a.units.(installedServiceController)
	if !ok {
		return fail(nodelifecycle.ReasonServiceUnavailable)
	}

	env := filepath.Join(a.opts.Root, policy.Application, policy.Environment)
	readState := func(ctx context.Context) (installedUnitState, error) {
		state, err := controller.installedState(ctx, policy.Unit, executable)
		if err != nil {
			return installedUnitState{}, err
		}
		if key, err := currentInstallKey(env); err != nil || key != item.Installed.TaskID {
			return installedUnitState{}, errInstalledServiceBinding
		}
		return state, nil
	}
	before, err := readState(ctx)
	if err != nil {
		return fail(nodelifecycle.ReasonServiceUnavailable)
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
		return fail(nodelifecycle.ReasonServiceUnavailable)
	}

	dispatched := item.Action == "restart" || (item.Action == "start" && before.state != "active")
	if item.Action == "stop" || dispatched {
		action, cancel := context.WithTimeout(ctx, policy.restartTimeout())
		defer cancel()
		if action.Err() != nil {
			out.State, out.Health = "", nodelifecycle.HealthUnknown
			return fail(nodelifecycle.ReasonServiceUnavailable)
		}
		switch item.Action {
		case "stop":
			return stopInstalledService(action, controller, policy, before, readState, item.Lease)
		case "start":
			err = controller.start(action, policy.Unit)
		case "restart":
			err = controller.restart(action, policy.Unit)
		}
		cancel()
		if err != nil {
			return unconfirmedInstalledService(item.Lease)
		}
	}

	health, cancel := context.WithTimeout(ctx, policy.healthTimeout())
	defer cancel()
	client, authorization, err := a.healthProbeClient(policy)
	if err != nil {
		client = nil
	}
	if item.Action == "status" {
		ready := client != nil && probeServiceHealth(health, client, policy, authorization)
		// Refresh the process state after the HTTP request in case the service exited.
		state, err := readState(ctx)
		if err != nil {
			out.State, out.Health = "", nodelifecycle.HealthUnknown
			return fail(nodelifecycle.ReasonServiceUnavailable)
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
			out.State, out.Health, out.Success = state.state, nodelifecycle.HealthHealthy, true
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
			out.Health = nodelifecycle.HealthUnhealthy
			return fail(nodelifecycle.ReasonHealthCheckFailed)
		}
		if out.Health == nodelifecycle.HealthNotRunning {
			return fail(nodelifecycle.ReasonServiceUnavailable)
		}
	}
	if dispatched {
		return unconfirmedInstalledService(item.Lease)
	}
	out.State, out.Health = "", nodelifecycle.HealthUnknown
	return fail(nodelifecycle.ReasonServiceUnavailable)
}

func stopInstalledService(ctx context.Context, controller installedServiceController, policy servicePolicy, before installedUnitState,
	observe func(context.Context) (installedUnitState, error), lease string) nodelifecycle.Result {
	stopped := controller.stop(ctx, policy.Unit) == nil
	for {
		after, err := observe(ctx)
		if err == nil {
			switch after.state {
			case "inactive":
				return nodelifecycle.Result{Lease: lease, State: "inactive", Health: nodelifecycle.HealthNotRunning, Success: true}
			case "failed":
				if stopped && policy.Package.Format == softwareElasticTar && after.elasticShutdownOf(before) {
					stopped = false
					// The vendor launcher may exit with 128+SIGTERM after a
					// successful graceful stop if the unit predates SuccessExitStatus=143.
					_ = controller.resetFailed(ctx, policy.Unit)
					continue
				}
				return nodelifecycle.Result{Lease: lease, State: "failed", Health: nodelifecycle.HealthNotRunning, Reason: nodelifecycle.ReasonServiceUnavailable}
			}
		}
		if !stopped || !waitForServiceHealth(ctx) {
			return unconfirmedInstalledService(lease)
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
		return nodelifecycle.HealthNotRunning
	default:
		return nodelifecycle.HealthUnknown
	}
}

func installedHealthResult(ready bool) (string, string) {
	if ready {
		return nodelifecycle.HealthHealthy, ""
	}
	return nodelifecycle.HealthUnhealthy, nodelifecycle.ReasonHealthCheckFailed
}

func unconfirmedInstalledService(lease string) nodelifecycle.Result {
	return nodelifecycle.Result{Lease: lease, Health: nodelifecycle.HealthUnknown, Reason: nodelifecycle.ReasonActionUnconfirmed, Uncertain: true}
}

func (a *agent) verifyInstalledService(policy servicePolicy, installation *nodelifecycle.Installation) (string, error) {
	env := filepath.Join(a.opts.Root, policy.Application, policy.Environment)
	dir := filepath.Join(env, "versions", installation.TaskID)
	receiptPath := filepath.Join(env, activationOutcomesName, installation.TaskID+".json")
	for _, path := range []string{filepath.Join(dir, "manifest.json"), receiptPath} {
		if !trustedInstalledPath(a.opts.Root, path) {
			return "", errInstalledServiceBinding
		}
	}
	if key, err := currentInstallKey(env); err != nil || key != installation.TaskID {
		return "", errInstalledServiceBinding
	}
	data, err := versionManifest(dir)
	if err != nil || data.TaskID != installation.TaskID || data.ReleaseID != installation.ReleaseID ||
		data.ArtifactSHA != installation.ArtifactSHA256 || data.ConfigSHA != installation.ConfigSHA256 ||
		data.PackageFormat != installation.PackageFormat {
		return "", errInstalledServiceBinding
	}
	receipt, err := readActivationReceipt(env, data)
	if err != nil || receipt.Result.Status != "succeeded" || receipt.Policy != policyHash(policy) {
		return "", errInstalledServiceBinding
	}
	for _, name := range []string{"payload", "config"} {
		if !trustedInstalledPath(a.opts.Root, filepath.Join(dir, name)) {
			return "", errInstalledServiceBinding
		}
	}
	executables := softwareExecutablePaths(data.PackageFormat)
	for _, name := range executables {
		if !trustedInstalledPath(a.opts.Root, filepath.Join(dir, "software", name)) {
			return "", errInstalledServiceBinding
		}
	}
	if data.PackageFormat == softwareElasticTar && (!trustedInstalledPath(a.opts.Root, elasticConfigurationPath(dir)) ||
		!trustedInstalledPath(a.opts.Root, filepath.Join(dir, "software.json"))) {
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
	} else if err := verifySoftwarePackage(dir, policy.Package); err != nil {
		// For Elasticsearch, the payload is the small archive descriptor. The
		// installed entry points are verified through the existing receipt without
		// fetching or rehashing the vendor archive.
		return "", errInstalledServiceBinding
	}
	if key, err := currentInstallKey(env); err != nil || key != installation.TaskID {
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
	if values["Id"] != unit || values["LoadState"] != "loaded" || !nodelifecycle.ValidState("status", values["ActiveState"]) ||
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
