package nodeagent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"liveops/internal/nodeprovision"
)

type SupervisorOptions struct {
	Agent                            Options
	StateDir, ReleasesDir, TrustFile string
	Role, RoleConfigFile             string
}

type agentSupervisor struct {
	opts                    SupervisorOptions
	client                  *agent
	child                   *exec.Cmd
	done                    chan struct{}
	receipt                 *provisionReceipt
	claimLease              string
	legacyAgentClaim        bool
	childDigest, childNonce string
	lifecycle               *roleLifecycle
}

type provisionReceipt struct {
	ID     string               `json:"id"`
	Result nodeprovision.Result `json:"result"`
}

func RunSupervisor(ctx context.Context, options SupervisorOptions) error {
	options.Role = nodeprovision.NormalizeRole(options.Role)
	if !nodeprovision.ValidRole(options.Role) {
		return errors.New("节点维护角色无效")
	}
	if options.Role != "agent" {
		cfg, err := readLocalProvisionJSON[nodeprovision.RoleConfig](options.RoleConfigFile)
		if err != nil || !filepath.IsAbs(options.RoleConfigFile) || !nodeprovision.ValidRoleConfig(cfg) || cfg.Role != options.Role {
			return errors.New("节点角色需要有效的本地拓扑许可文件")
		}
	}

	if !filepath.IsAbs(options.StateDir) || !filepath.IsAbs(options.ReleasesDir) || !filepath.IsAbs(options.TrustFile) ||
		filepath.Clean(options.StateDir) == filepath.Clean(options.Agent.Root) {
		return errors.New("节点维护需要独立私有目录、本地发行目录和摘要政策文件")
	}
	root, err := os.Stat(options.StateDir)
	if err != nil || !root.IsDir() || root.Mode().Perm()&0077 != 0 {
		return errors.New("节点维护状态目录必须为私有目录")
	}
	lock, err := lockRoot(options.StateDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	client, err := newAgent(options.Agent)
	if err != nil {
		return err
	}
	s := agentSupervisor{opts: options, client: client}
	defer s.stop()
	if err := s.loadLifecycle(); err != nil {
		return err
	}
	pending, err := readLocalProvisionJSON[provisionReceipt](s.statePath("pending-receipt.json"))
	if err == nil && pending.ID != "" {
		s.receipt = &pending
	}
	if _, err = os.Stat(s.active()); err == nil {
		if options.Role == "agent" && !s.roleStopped() && s.receipt == nil && (s.lifecycle == nil || !s.lifecycle.Pending) {
			if _, _, err = s.launch(ctx); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	delay := client.opts.PollInterval
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		if err = s.poll(ctx); err != nil && ctx.Err() == nil {
			log.Print("liveops-agent: 节点维护任务或回执暂不可用")
		}
		timer.Reset(delay)
	}
}

func (s *agentSupervisor) restartRole(ctx context.Context) {
	if s.roleStopped() {
		return
	}
	if s.done != nil {
		select {
		case <-s.done:
			s.stop()
		default:
			return
		}
	}
	if _, err := os.Lstat(s.active()); err == nil {
		if _, _, err = s.launch(ctx); err != nil && ctx.Err() == nil {
			log.Printf("liveops-agent: %s 已安装角色未就绪，稍后重试", s.opts.Role)
		}
	}
}

func (s *agentSupervisor) statePath(name string) string { return filepath.Join(s.opts.StateDir, name) }
func (s *agentSupervisor) active() string               { return s.statePath(s.binaryName()) }
func (s *agentSupervisor) previous() string {
	return filepath.Join(s.opts.StateDir, s.binaryName()+".previous")
}

func (s *agentSupervisor) binaryName() string {
	if s.opts.Role == "agent" {
		return "liveops-agent"
	}
	return "liveops-agent-" + s.opts.Role
}

func readLocalProvisionJSON[T any](path string) (T, error) {
	var out T
	f, err := os.Open(path)
	if err != nil {
		return out, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return out, err
	}
	if !st.Mode().IsRegular() || st.Size() > 64<<10 {
		return out, errors.New("节点维护配置文件无效")
	}
	d := json.NewDecoder(io.LimitReader(f, (64<<10)+1))
	d.DisallowUnknownFields()
	if d.Decode(&out) != nil || d.Decode(new(any)) != io.EOF {
		return out, errors.New("节点维护配置格式无效")
	}
	return out, nil
}

func (s *agentSupervisor) candidate() (nodeprovision.Candidate, error) {
	value, err := readLocalProvisionJSON[nodeprovision.Candidate](filepath.Join(s.opts.ReleasesDir, "release.json"))
	if err != nil {
		return value, err
	}
	trust, err := readLocalProvisionJSON[map[string]string](s.opts.TrustFile)
	if err != nil {
		return value, err
	}
	if nodeprovision.NormalizeRole(value.Role) != s.opts.Role || !nodeprovision.ValidVersion(value.Version) || !nodeprovision.ValidDigest(value.Digest) || trust[value.Version] != value.Digest {
		return value, errors.New("节点发行不在本地可信摘要政策内")
	}
	f, err := s.openCandidate(value.Version)
	if err != nil {
		return value, err
	}
	defer f.Close()
	actual, err := provisionDigest(f)
	if err != nil || actual != value.Digest {
		return value, errors.New("节点候选文件摘要不匹配")
	}
	return value, nil
}

func (s *agentSupervisor) openCandidate(version string) (*os.File, error) {
	if !nodeprovision.ValidVersion(version) {
		return nil, errors.New("节点发行版本无效")
	}
	root, err := os.OpenRoot(s.opts.ReleasesDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(filepath.Join(version, s.binaryName()))
}

func (s *agentSupervisor) call(ctx context.Context, path string, in, out any, headers http.Header) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	limit, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	response, err := s.client.requestHeaders(limit, http.MethodPost, path, "", body, headers)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(response.Body, 16<<10)).Decode(out)
}

func (s *agentSupervisor) poll(ctx context.Context) error {
	if s.lifecycle != nil && s.lifecycle.Process != nil {
		if err := s.finishRoleStop(); err != nil {
			return err
		}
	}
	if err := s.flushProvisionReceipt(ctx); err != nil {
		return err
	}
	s.restartRole(ctx)
	if candidate, err := s.candidate(); err == nil {
		if err = s.call(ctx, nodeprovision.CandidatePath, candidate, nil, nil); err != nil {
			var response *responseError
			if !errors.As(err, &response) || response.code != http.StatusConflict {
				return err
			}
		}
	}
	var payload struct {
		Work *nodeprovision.Work `json:"work"`
	}
	claim := nodeprovision.ClaimPath
	if s.opts.Role != "agent" {
		claim += "?role=" + s.opts.Role
	}
	headers := make(http.Header)
	headers.Set(nodeprovision.LifecycleHeader, "1")
	if !s.legacyAgentClaim {
		if err := s.loadClaimLease(); err != nil {
			return err
		}
		headers.Set(nodeprovision.ClaimLeaseHeader, s.claimLease)
	}
	err := s.call(ctx, claim, nil, &payload, headers)
	var rejection *responseError
	if s.opts.Role == "agent" && !s.legacyAgentClaim && errors.As(err, &rejection) && rejection.code == http.StatusUnprocessableEntity {
		// Previous control planes reject client-generated Agent leases.
		headers.Del(nodeprovision.ClaimLeaseHeader)
		err = s.call(ctx, claim, nil, &payload, headers)
		if err == nil {
			s.legacyAgentClaim = true
		}
	}
	if err != nil || payload.Work == nil {
		return err
	}
	work := *payload.Work
	lifecycle := nodeprovision.IsRoleLifecycle(work.Action)
	if !safeComponent(work.ID, 128) || !nodeprovision.ValidDigest(work.Lease) ||
		(!nodeprovision.ValidAction(work.Action) && !lifecycle) || nodeprovision.NormalizeRole(work.Role) != s.opts.Role {
		return errors.New("节点维护任务格式无效")
	}
	var result nodeprovision.Result
	if lifecycle {
		journaled, err := s.applyRoleLifecycle(ctx, work)
		if err != nil || journaled {
			return err
		}
		result = nodeprovision.Result{Role: s.opts.Role, Lease: work.Lease, Status: "failed"}
	} else {
		result = s.apply(ctx, work)
	}
	receipt := provisionReceipt{ID: work.ID, Result: result}
	if err := writeActivationJSON(s.statePath("pending-receipt.json"), receipt); err != nil {
		return err
	}
	s.receipt = &receipt
	return nil
}

func (s *agentSupervisor) loadClaimLease() error {
	if s.claimLease != "" {
		return nil
	}
	path := s.statePath("provision-claim-lease.json")
	token, err := readLocalProvisionJSON[string](path)
	if errors.Is(err, os.ErrNotExist) {
		var random [32]byte
		if _, err = rand.Read(random[:]); err != nil {
			return err
		}
		token = hex.EncodeToString(random[:])
		if err = writeActivationJSON(path, token); err != nil {
			return err
		}
	} else if err != nil || !nodeprovision.ValidDigest(token) {
		return errors.New("节点维护领取凭据无效")
	}
	s.claimLease = token
	return nil
}

func (s *agentSupervisor) flushProvisionReceipt(ctx context.Context) error {
	receipt := s.receipt
	fromLifecycle := receipt == nil && s.lifecycle != nil && s.lifecycle.Pending
	if fromLifecycle {
		receipt = &provisionReceipt{
			ID: s.lifecycle.Work.ID,
			Result: nodeprovision.Result{
				Role: s.opts.Role, Lease: s.lifecycle.Work.Lease, Status: "succeeded",
				Nonce: s.lifecycle.Nonce, Digest: s.lifecycle.Work.Digest,
			},
		}
	}
	if receipt == nil {
		return nil
	}
	err := s.call(ctx, nodeprovision.ResultPath+receipt.ID, receipt.Result, nil, nil)
	var rejection *responseError
	if err != nil {
		if !errors.As(err, &rejection) || rejection.code != http.StatusConflict {
			return err
		}
		if err = writeActivationJSON(s.statePath("unconfirmed-receipt.json"), receipt); err != nil {
			return err
		}
	}
	if err = s.removeProvisionFile("provision-claim-lease.json"); err != nil {
		return err
	}
	s.claimLease = ""
	if fromLifecycle {
		state := *s.lifecycle
		state.Pending = false
		return s.storeLifecycle(state)
	}
	if err = s.removeProvisionFile("pending-receipt.json"); err != nil {
		return err
	}
	s.receipt = nil
	return nil
}

func (s *agentSupervisor) removeProvisionFile(name string) error {
	if err := os.Remove(s.statePath(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(s.opts.StateDir)
}

func (s *agentSupervisor) stage(spec nodeprovision.Candidate) (string, error) {
	trust, err := readLocalProvisionJSON[map[string]string](s.opts.TrustFile)
	if err != nil || nodeprovision.NormalizeRole(spec.Role) != s.opts.Role ||
		!nodeprovision.ValidVersion(spec.Version) || !nodeprovision.ValidDigest(spec.Digest) || trust[spec.Version] != spec.Digest {
		return "", errors.New("任务候选不在当前本地许可内")
	}
	in, err := s.openCandidate(spec.Version)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.CreateTemp(s.opts.StateDir, "agent-stage-")
	if err != nil {
		return "", err
	}
	path := out.Name()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(in, maxProvisionBinarySize+1))
	if err == nil && (n > maxProvisionBinarySize || hex.EncodeToString(hash.Sum(nil)) != spec.Digest) {
		err = errors.New("节点候选暂存摘要不匹配")
	}
	if err == nil {
		err = out.Chmod(0700)
	}
	if err == nil {
		err = out.Sync()
	}
	closeErr := out.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func (s *agentSupervisor) apply(ctx context.Context, work nodeprovision.Work) nodeprovision.Result {
	out := nodeprovision.Result{Role: work.Role, Lease: work.Lease, Status: "failed"}
	if !s.matchesRoleConfig(work.Config) {
		return out
	}
	hasActive := false
	if _, err := os.Lstat(s.active()); err == nil {
		hasActive = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return out
	}
	if work.Action == "uninstall" {
		if hasActive {
			s.stop()
			if err := os.Rename(s.active(), filepath.Join(s.opts.StateDir, s.binaryName()+".retired")); err != nil {
				s.restartRole(ctx)
				return out
			}
		}
		if err := s.clearRoleInstallation(); err != nil {
			return out
		}
		out.Status = "succeeded"
		return out
	}
	if (work.Action == "install" && hasActive) || (work.Action == "upgrade" && !hasActive) {
		return out
	}
	staged, err := s.stage(work.Candidate)
	if err != nil {
		return out
	}
	defer os.Remove(staged)
	if !hasActive {
		if err := s.clearRoleInstallation(); err != nil {
			return out
		}
	}
	if hasActive {
		next := filepath.Join(s.opts.StateDir, "previous-next")
		if err = os.Remove(next); err != nil && !errors.Is(err, os.ErrNotExist) {
			return out
		}
		if err = os.Link(s.active(), next); err != nil {
			return out
		}
		if err = os.Rename(next, s.previous()); err != nil {
			return out
		}
		s.stop()
	}
	wasStopped := s.roleStopped()
	if err = os.Rename(staged, s.active()); err == nil {
		var digest, nonce string
		digest, nonce, err = s.launch(ctx)
		if err == nil && digest == work.Digest {
			installed := work.Candidate
			installed.Role = s.opts.Role
			if err = s.recordRoleInstallation(installed); err == nil {
				out.Status, out.Digest, out.Nonce = "succeeded", digest, nonce
				return out
			}
		}
	}
	s.stop()
	if !hasActive {
		_ = os.Remove(s.active())
		return out
	}
	if err = os.Rename(s.previous(), s.active()); err != nil || wasStopped {
		return out
	}
	recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	if digest, nonce, err := s.launch(recoverCtx); err == nil && digest != work.Digest {
		out.Status, out.Digest, out.Nonce = "rolled_back", digest, nonce
	}
	return out
}

func (s *agentSupervisor) launch(ctx context.Context) (string, string, error) {
	st, err := os.Lstat(s.active())
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0100 == 0 || st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return "", "", errors.New("当前节点入口文件无效")
	}
	return s.launchRole(ctx, nil)
}

func (s *agentSupervisor) launchRole(ctx context.Context, executable *os.File) (string, string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", "", err
	}
	nonce := hex.EncodeToString(random[:])
	opts := s.opts.Agent
	args := []string{"-server", opts.ServerURL, "-node", opts.NodeID, "-root", opts.Root,
		"-services-file", opts.ServicesFile, "-exchange-root", opts.ExchangeRoot, "-exchange-prefix", opts.ExchangePrefix,
		"-operations-file", opts.OperationsFile, "-peer-checks-file", opts.PeerChecksFile}
	if opts.AllowInsecureHTTP {
		args = append(args, "-allow-http")
	}
	child := exec.Command(s.active(), args...)
	child.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		if key != "LIVEOPS_AGENT_TOKEN" && key != "LIVEOPS_AGENT_IAC_OPERATIONS_FILE" && key != "LIVEOPS_AGENT_STACK_STATUS_FILE" && key != provisionBootNonce && key != provisionBootDirectory && key != provisionRoleConfig && key != provisionExecFD && !strings.HasPrefix(key, "LIVEOPS_AGENT_SUPERVISOR_") {
			child.Env = append(child.Env, v)
		}
	}
	child.Env = append(child.Env, "LIVEOPS_AGENT_TOKEN="+opts.Token, provisionBootNonce+"="+nonce, provisionBootDirectory+"="+s.opts.StateDir)
	if executable != nil {
		// Execute the same inode that was opened and hashed for this start.
		child.Path = "/proc/self/fd/3"
		child.ExtraFiles = []*os.File{executable}
		child.Env = append(child.Env, provisionExecFD+"=3")
	}
	if opts.IACOperationsFile != "" {
		// Older child binaries ignore the environment setting. An extra flag
		// would prevent booting a previous Agent during rollback.
		child.Env = append(child.Env, "LIVEOPS_AGENT_IAC_OPERATIONS_FILE="+opts.IACOperationsFile)
	}
	if opts.StackStatusFile != "" {
		child.Env = append(child.Env, "LIVEOPS_AGENT_STACK_STATUS_FILE="+opts.StackStatusFile)
	}
	if s.opts.Role != "agent" {
		child.Env = append(child.Env, provisionRoleConfig+"="+s.opts.RoleConfigFile)
	}
	started := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Linux binds Pdeathsig to the thread that creates the child.
		// Hold that thread until the child has been reaped.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := child.Start()
		started <- err
		if err == nil {
			_ = child.Wait()
		}
	}()
	if err := <-started; err != nil {
		return "", "", err
	}
	s.child, s.done = child, done
	limit, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	marker := filepath.Join(s.opts.StateDir, "boot-"+nonce)
	defer os.Remove(marker)
	for {
		select {
		case <-done:
			return "", "", errors.New("节点子进程在就绪前退出")
		case <-limit.Done():
			s.stop()
			return "", "", errors.New("节点子进程未完成启动回执")
		case <-ticker.C:
			b, err := os.ReadFile(marker)
			if err == nil && nodeprovision.ValidDigest(string(b)) {
				select {
				case <-done:
					return "", "", errors.New("节点子进程随后退出")
				default:
				}
				s.childDigest, s.childNonce = string(b), nonce
				return s.childDigest, s.childNonce, nil
			}
		}
	}
}

func (s *agentSupervisor) stop() {
	if s.child == nil {
		return
	}
	child, done := s.child, s.done
	s.child, s.done = nil, nil
	s.childDigest, s.childNonce = "", ""
	_ = child.Process.Signal(syscall.SIGTERM)
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		_ = child.Process.Kill()
		<-done
	}
}
