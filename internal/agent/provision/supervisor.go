package provision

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

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

type SupervisorOptions struct {
	Agent                            transport.Options
	StateDir, ReleasesDir, TrustFile string
}

type agentSupervisor struct {
	opts                    SupervisorOptions
	client                  *transport.Client
	child                   *exec.Cmd
	done                    chan struct{}
	receipt                 *provisionReceipt
	claimLease              string
	childDigest, childNonce string
}

type provisionReceipt struct {
	ID     string                     `json:"id"`
	Result agentproto.ProvisionResult `json:"result"`
}

func RunSupervisor(ctx context.Context, options SupervisorOptions) error {
	if !filepath.IsAbs(options.StateDir) || !filepath.IsAbs(options.ReleasesDir) || !filepath.IsAbs(options.TrustFile) ||
		filepath.Clean(options.StateDir) == filepath.Clean(options.Agent.Root) {
		return errors.New("节点维护需要独立私有目录、本地发行目录和摘要政策文件")
	}
	root, err := os.Stat(options.StateDir)
	if err != nil || !root.IsDir() || root.Mode().Perm()&0077 != 0 {
		return errors.New("节点维护状态目录必须为私有目录")
	}
	lock, err := transport.LockRoot(options.StateDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	client, err := transport.NewClient(options.Agent)
	if err != nil {
		return err
	}
	s := agentSupervisor{opts: options, client: client}
	defer s.Stop()
	pending, err := readLocalProvisionJSON[provisionReceipt](s.statePath("pending-receipt.json"))
	if err == nil && pending.ID != "" {
		s.receipt = &pending
	}
	if _, err = os.Stat(s.ActivePath()); err == nil {
		if s.receipt == nil {
			if _, _, err = s.Launch(ctx); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	delay := client.Opts.PollInterval
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		if err = s.poll(ctx); err != nil && ctx.Err() == nil {
			log.Print("hiops-agent: 节点维护任务或回执暂不可用")
		}
		timer.Reset(delay)
	}
}

func (s *agentSupervisor) restartAgent(ctx context.Context) {
	if s.done != nil {
		select {
		case <-s.done:
			s.Stop()
		default:
			return
		}
	}
	if _, err := os.Lstat(s.ActivePath()); err == nil {
		if _, _, err = s.Launch(ctx); err != nil && ctx.Err() == nil {
			log.Print("hiops-agent: 已安装节点程序未就绪，稍后重试")
		}
	}
}

func (s *agentSupervisor) statePath(name string) string { return filepath.Join(s.opts.StateDir, name) }
func (s *agentSupervisor) ActivePath() string           { return s.statePath(s.BinaryName()) }
func (s *agentSupervisor) previous() string {
	return filepath.Join(s.opts.StateDir, s.BinaryName()+".previous")
}
func (s *agentSupervisor) BinaryName() string { return "hiops-agent" }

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

func (s *agentSupervisor) candidate() (agentproto.ProvisionCandidate, error) {
	value, err := readLocalProvisionJSON[agentproto.ProvisionCandidate](filepath.Join(s.opts.ReleasesDir, "release.json"))
	if err != nil {
		return value, err
	}
	trust, err := readLocalProvisionJSON[map[string]string](s.opts.TrustFile)
	if err != nil {
		return value, err
	}
	if !agentproto.ValidProvisionVersion(value.Version) || !agentproto.ValidProvisionDigest(value.Digest) || trust[value.Version] != value.Digest {
		return value, errors.New("节点发行不在本地可信摘要政策内")
	}
	f, err := s.openCandidate(value.Version)
	if err != nil {
		return value, err
	}
	defer f.Close()
	actual, err := transport.ProvisionDigest(f)
	if err != nil || actual != value.Digest {
		return value, errors.New("节点候选文件摘要不匹配")
	}
	return value, nil
}

func (s *agentSupervisor) openCandidate(version string) (*os.File, error) {
	if !agentproto.ValidProvisionVersion(version) {
		return nil, errors.New("节点发行版本无效")
	}
	root, err := os.OpenRoot(s.opts.ReleasesDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(filepath.Join(version, s.BinaryName()))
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
	response, err := s.client.RequestHeaders(limit, http.MethodPost, path, "", body, headers)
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
	if err := s.flushProvisionReceipt(ctx); err != nil {
		return err
	}
	s.restartAgent(ctx)
	if candidate, err := s.candidate(); err == nil {
		if err = s.call(ctx, agentproto.ProvisionCandidatePath, candidate, nil, nil); err != nil {
			var response *transport.ResponseError
			if !errors.As(err, &response) || response.Code != http.StatusConflict {
				return err
			}
		}
	}
	var payload struct {
		Work *agentproto.ProvisionWork `json:"work"`
	}
	headers := make(http.Header)
	if err := s.loadClaimLease(); err != nil {
		return err
	}
	headers.Set(agentproto.ProvisionClaimLeaseHeader, s.claimLease)
	err := s.call(ctx, agentproto.ProvisionClaimPath, nil, &payload, headers)
	if err != nil || payload.Work == nil {
		return err
	}
	work := *payload.Work
	if !transport.SafeComponent(work.ID, 128) || !agentproto.ValidProvisionDigest(work.Lease) || !agentproto.ValidProvisionAction(work.Action) {
		return errors.New("节点维护任务格式无效")
	}
	result := s.apply(ctx, work)
	receipt := provisionReceipt{ID: work.ID, Result: result}
	if err := transport.WriteJSON(s.statePath("pending-receipt.json"), receipt); err != nil {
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
		if err = transport.WriteJSON(path, token); err != nil {
			return err
		}
	} else if err != nil || !agentproto.ValidProvisionDigest(token) {
		return errors.New("节点维护领取凭据无效")
	}
	s.claimLease = token
	return nil
}

func (s *agentSupervisor) flushProvisionReceipt(ctx context.Context) error {
	receipt := s.receipt
	if receipt == nil {
		return nil
	}
	err := s.call(ctx, agentproto.ProvisionResultPath+receipt.ID, receipt.Result, nil, nil)
	var rejection *transport.ResponseError
	if err != nil {
		if !errors.As(err, &rejection) || rejection.Code != http.StatusConflict {
			return err
		}
		if err = transport.WriteJSON(s.statePath("unconfirmed-receipt.json"), receipt); err != nil {
			return err
		}
	}
	if err = s.removeProvisionFile("provision-claim-lease.json"); err != nil {
		return err
	}
	s.claimLease = ""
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
	return transport.SyncDirectory(s.opts.StateDir)
}

func (s *agentSupervisor) Stage(spec agentproto.ProvisionCandidate) (string, error) {
	trust, err := readLocalProvisionJSON[map[string]string](s.opts.TrustFile)
	if err != nil || !agentproto.ValidProvisionVersion(spec.Version) || !agentproto.ValidProvisionDigest(spec.Digest) || trust[spec.Version] != spec.Digest {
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
	n, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(in, transport.MaxProvisionBinarySize+1))
	if err == nil && (n > transport.MaxProvisionBinarySize || hex.EncodeToString(hash.Sum(nil)) != spec.Digest) {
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

func (s *agentSupervisor) apply(ctx context.Context, work agentproto.ProvisionWork) agentproto.ProvisionResult {
	out := agentproto.ProvisionResult{Lease: work.Lease, Status: "failed"}
	hasActive := false
	if _, err := os.Lstat(s.ActivePath()); err == nil {
		hasActive = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return out
	}
	if work.Action == "uninstall" {
		if hasActive {
			s.Stop()
			if err := os.Rename(s.ActivePath(), filepath.Join(s.opts.StateDir, s.BinaryName()+".retired")); err != nil {
				s.restartAgent(ctx)
				return out
			}
		}
		out.Status = "succeeded"
		return out
	}
	if (work.Action == "install" && hasActive) || (work.Action == "upgrade" && !hasActive) {
		return out
	}
	staged, err := s.Stage(work.ProvisionCandidate)
	if err != nil {
		return out
	}
	defer os.Remove(staged)
	if hasActive {
		next := filepath.Join(s.opts.StateDir, "previous-next")
		if err = os.Remove(next); err != nil && !errors.Is(err, os.ErrNotExist) {
			return out
		}
		if err = os.Link(s.ActivePath(), next); err != nil {
			return out
		}
		if err = os.Rename(next, s.previous()); err != nil {
			return out
		}
		s.Stop()
	}
	if err = os.Rename(staged, s.ActivePath()); err == nil {
		var digest, nonce string
		digest, nonce, err = s.Launch(ctx)
		if err == nil && digest == work.Digest {
			out.Status, out.Digest, out.Nonce = "succeeded", digest, nonce
			return out
		}
	}
	s.Stop()
	if !hasActive {
		_ = os.Remove(s.ActivePath())
		return out
	}
	if err = os.Rename(s.previous(), s.ActivePath()); err != nil {
		return out
	}
	recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	if digest, nonce, err := s.Launch(recoverCtx); err == nil && digest != work.Digest {
		out.Status, out.Digest, out.Nonce = "rolled_back", digest, nonce
	}
	return out
}

func (s *agentSupervisor) Launch(ctx context.Context) (string, string, error) {
	st, err := os.Lstat(s.ActivePath())
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0100 == 0 || st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return "", "", errors.New("当前节点入口文件无效")
	}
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
	child := exec.Command(s.ActivePath(), args...)
	child.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		if key != "HIOPS_AGENT_TOKEN_FILE" && key != "HIOPS_AGENT_STACK_STATUS_FILE" && key != transport.ProvisionBootNonce && key != transport.ProvisionBootDirectory && key != transport.ProvisionExecFD && !strings.HasPrefix(key, "HIOPS_AGENT_SUPERVISOR_") {
			child.Env = append(child.Env, v)
		}
	}
	if opts.Token != "" {
		tokenFile := filepath.Join(s.opts.StateDir, "agent.token")
		if err := os.WriteFile(tokenFile, []byte(opts.Token), 0600); err != nil {
			return "", "", err
		}
		child.Env = append(child.Env, "HIOPS_AGENT_TOKEN_FILE="+tokenFile)
	}
	child.Env = append(child.Env, transport.ProvisionBootNonce+"="+nonce, transport.ProvisionBootDirectory+"="+s.opts.StateDir)
	if opts.StackStatusFile != "" {
		child.Env = append(child.Env, "HIOPS_AGENT_STACK_STATUS_FILE="+opts.StackStatusFile)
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
			s.Stop()
			return "", "", errors.New("节点子进程未完成启动回执")
		case <-ticker.C:
			b, err := os.ReadFile(marker)
			if err == nil && agentproto.ValidProvisionDigest(string(b)) {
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

func (s *agentSupervisor) Stop() {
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
