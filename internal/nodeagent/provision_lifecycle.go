package nodeagent

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"

	"liveops/internal/nodeprovision"
)

const roleLifecycleFile = "role-lifecycle.json"

// roleLifecycle preserves the last locally completed action and its receipt.
// A non-nil Process records a stop committed before the child was reaped.
type roleLifecycle struct {
	Work    nodeprovision.Work `json:"work"`
	Nonce   string             `json:"nonce"`
	Pending bool               `json:"pending"`
	Process *roleProcess       `json:"process,omitempty"`
}

// A persisted process identity is used only to check for exit. Signals are
// delivered exclusively through the exec.Cmd owned by this supervisor.
type roleProcess struct {
	PID       int    `json:"pid"`
	BootID    string `json:"bootId"`
	StartTime string `json:"startTime"`
}

func (s *agentSupervisor) loadLifecycle() error {
	state, err := readLocalProvisionJSON[roleLifecycle](s.statePath(roleLifecycleFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !safeComponent(state.Work.ID, 128) || state.Work.Role != s.opts.Role ||
		!nodeprovision.IsRoleLifecycle(state.Work.Action) || !nodeprovision.ValidVersion(state.Work.Version) ||
		!nodeprovision.ValidDigest(state.Work.Lease) || !nodeprovision.ValidDigest(state.Work.Digest) ||
		!nodeprovision.ValidDigest(state.Nonce) ||
		(state.Process != nil && (!state.Pending || state.Work.Action != "stop" ||
			state.Process.PID < 2 || state.Process.BootID == "" || state.Process.StartTime == "")) {
		return errors.New("本地角色启停记录无效")
	}
	s.lifecycle = &state
	return nil
}

func (s *agentSupervisor) storeLifecycle(state roleLifecycle) error {
	if err := writeActivationJSON(s.statePath(roleLifecycleFile), state); err != nil {
		return err
	}
	s.lifecycle = &state
	return nil
}

func (s *agentSupervisor) clearRoleInstallation() error {
	if err := s.removeProvisionFile("installed-release.json"); err != nil {
		return err
	}
	if err := s.removeProvisionFile(roleLifecycleFile); err != nil {
		return err
	}
	s.lifecycle = nil
	return nil
}

func (s *agentSupervisor) roleStopped() bool {
	return s.lifecycle != nil && s.lifecycle.Work.Action == "stop"
}

func (s *agentSupervisor) recordRoleInstallation(installed nodeprovision.Candidate) error {
	path := s.statePath("installed-release.json")
	if err := writeActivationJSON(path, installed); err != nil {
		return err
	}
	if s.lifecycle != nil {
		if err := s.removeProvisionFile(roleLifecycleFile); err != nil {
			_ = writeActivationJSON(path, s.lifecycle.Work.Candidate)
			return err
		}
		s.lifecycle = nil
	}
	return nil
}

func (s *agentSupervisor) matchesRoleConfig(config *nodeprovision.RoleConfig) bool {
	if s.opts.Role == "agent" {
		return config == nil
	}
	local, err := readLocalProvisionJSON[nodeprovision.RoleConfig](s.opts.RoleConfigFile)
	return err == nil && config != nil && nodeprovision.ValidRoleConfig(local) &&
		local.Role == s.opts.Role && nodeprovision.SameRoleConfig(local, *config)
}

func (s *agentSupervisor) installedRelease(spec nodeprovision.Candidate) (_ *os.File, _ os.FileInfo, err error) {
	if !nodeprovision.ValidVersion(spec.Version) || !nodeprovision.ValidDigest(spec.Digest) {
		return nil, nil, errors.New("角色安装身份无效")
	}
	fd, err := syscall.Open(s.active(), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	f := os.NewFile(uintptr(fd), s.active())
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0100 == 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return nil, nil, errors.New("已安装角色入口文件无效")
	}
	digest, err := provisionDigest(f)
	if err != nil || digest != spec.Digest {
		return nil, nil, errors.New("已安装角色摘要不匹配")
	}
	path := s.statePath("installed-release.json")
	installed, err := readLocalProvisionJSON[nodeprovision.Candidate](path)
	if errors.Is(err, os.ErrNotExist) {
		// An active installation from the previous supervisor has no manifest.
		// Match its bytes against the authorized local version and digest.
		trust, err := readLocalProvisionJSON[map[string]string](s.opts.TrustFile)
		if err != nil || trust[spec.Version] != spec.Digest {
			return nil, nil, errors.New("旧版角色安装不在本地可信摘要政策内")
		}
		if err := writeActivationJSON(path, spec); err != nil {
			return nil, nil, err
		}
	} else if err != nil || installed != spec {
		return nil, nil, errors.New("已安装角色版本不匹配")
	}
	return f, info, nil
}

func (s *agentSupervisor) applyRoleLifecycle(ctx context.Context, work nodeprovision.Work) (bool, error) {
	if work.Role != s.opts.Role || !s.matchesRoleConfig(work.Config) {
		return false, nil
	}
	executable, installed, err := s.installedRelease(work.Candidate)
	if err != nil {
		return false, nil
	}
	defer executable.Close()
	if s.lifecycle != nil && s.lifecycle.Work.ID == work.ID {
		old := s.lifecycle.Work
		if old.Action != work.Action || old.Lease != work.Lease || old.Candidate != work.Candidate ||
			(old.Config == nil) != (work.Config == nil) || old.Config != nil && !nodeprovision.SameRoleConfig(*old.Config, *work.Config) {
			return false, nil
		}
		state := *s.lifecycle
		state.Pending = true
		return true, s.storeLifecycle(state)
	}
	if work.Action == "start" {
		if !s.roleStopped() || s.child != nil {
			return false, nil
		}
		digest, nonce, err := s.launchRole(ctx, executable)
		if err != nil || digest != work.Digest || !s.childMatches(installed) {
			s.stop()
			return false, nil
		}
		if err := s.storeLifecycle(roleLifecycle{Work: work, Nonce: nonce, Pending: true}); err != nil {
			s.stop()
			return false, err
		}
		return true, nil
	}
	if s.roleStopped() || s.childDigest != work.Digest || !nodeprovision.ValidDigest(s.childNonce) || !s.childMatches(installed) {
		return false, nil
	}
	process, err := observeRoleProcess(s.child.Process.Pid)
	if err != nil {
		return false, nil
	}
	state := roleLifecycle{Work: work, Nonce: s.childNonce, Pending: true, Process: &process}
	if err := s.storeLifecycle(state); err != nil {
		return false, err
	}
	return true, s.finishRoleStop()
}

func (s *agentSupervisor) childMatches(installed os.FileInfo) bool {
	if s.child == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
	}
	running, err := os.Stat("/proc/" + strconv.Itoa(s.child.Process.Pid) + "/exe")
	return err == nil && os.SameFile(running, installed)
}

func (s *agentSupervisor) finishRoleStop() error {
	state := *s.lifecycle
	if s.child != nil {
		// The only path with an active exec.Cmd here recorded that exact child
		// before invoking this function. After a restart only the kernel's
		// parent-death signal owns the old child.
		if s.child.Process.Pid != state.Process.PID || s.childNonce != state.Nonce {
			return errors.New("角色停止记录与本地子进程不匹配")
		}
		s.stop()
	} else {
		running, err := observeRoleProcess(state.Process.PID)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && running == *state.Process {
			return errors.New("等待先前角色子进程退出")
		}
	}
	state.Process = nil
	return s.storeLifecycle(state)
}

func observeRoleProcess(pid int) (roleProcess, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return roleProcess{}, err
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return roleProcess{}, err
	}
	end := strings.LastIndexByte(string(raw), ')')
	if end == -1 {
		return roleProcess{}, errors.New("无法读取本地角色进程身份")
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) <= 19 {
		return roleProcess{}, errors.New("无法读取本地角色进程身份")
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return roleProcess{}, os.ErrNotExist
	}
	// After the executable name, Linux stat starts at field 3 (state).
	// Field 22 contains the process start tick within this kernel boot.
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return roleProcess{}, err
	}
	return roleProcess{PID: pid, BootID: strings.TrimSpace(string(boot)), StartTime: fields[19]}, nil
}
