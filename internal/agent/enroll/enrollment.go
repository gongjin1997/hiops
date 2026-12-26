package enroll

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	agenttr "hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

type EnrollmentOptions struct {
	StateDir   string
	TicketFile string
	AllowHTTP  bool
	Foreground bool
	System     bool
}

// Enroll is a local, operator-invoked bootstrap. The long-lived node secret is
// generated and persisted on the target before the claim leaves this process.
func Enroll(ctx context.Context, opts EnrollmentOptions, input io.Reader, output io.Writer, runAgent func(context.Context, agenttr.Options) error) error {
	if opts.System && (os.Geteuid() != 0 || opts.Foreground) {
		return errors.New("--system 用于本机 root 安装系统单元，不能与 --foreground 合用")
	}
	ticket, err := readTicket(opts.TicketFile, input, opts.AllowHTTP)
	if err != nil {
		return err
	}
	if err = VerifyHost(ticket.Name, ticket.Address); err != nil {
		return err
	}
	digest, err := CurrentAgentDigest()
	if err != nil {
		return err
	}
	dir, err := Directory(opts.StateDir)
	if err != nil {
		return err
	}
	p, err := Stage(ctx, dir, ticket, digest, opts.AllowHTTP)
	if err != nil {
		return err
	}
	if opts.Foreground {
		fmt.Fprintln(output, "已领取主机接入，正在以前台方式启动 Agent。")
		return runAgent(ctx, agenttr.Options{EnrollmentDir: dir})
	}
	if err = installEnrollmentService(ctx, dir, p, opts.System, output); err != nil {
		return err
	}
	// systemd has exec'd the installed binary; wait for that process to commit
	// a confirmed server receipt before returning a successful installation.
	limit, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, e := ReadProfile(dir)
		if e != nil {
			return e
		}
		if current.ID != p.ID || current.Credential != p.Credential {
			return errors.New("接入状态在启动过程中发生变化")
		}
		if current.Phase == "online" {
			fmt.Fprintln(output, "平台已确认本机 Agent 启动。节点 ID", p.NodeID)
			return nil
		}
		select {
		case <-ticker.C:
		case <-limit.Done():
			return errors.New("本地服务已安装，尚未取得启动回执；可用同一接入文件继续并查看此单元的 systemd 日志")
		}
	}
}

func Stage(ctx context.Context, dir string, t agentproto.EnrollTicket, digest string, allowHTTP bool) (enrollmentProfile, error) {
	var p enrollmentProfile
	lock, err := agenttr.LockNodeDirectory(dir, ".enrollment.lock")
	if err != nil {
		return p, err
	}
	defer lock.Close()
	p, err = ReadProfile(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		p, err = newEnrollmentProfile(t, digest, allowHTTP)
		if err != nil {
			return p, err
		}
		if err = SaveProfile(dir, p); err != nil {
			return p, err
		}
	case err != nil:
		return p, err
	default:
		if p.Server != t.Server || p.NodeID != t.NodeID || p.Name != t.Name || p.Environment != t.Environment || p.Address != t.Address {
			return p, errors.New("该状态目录已经绑定另一台主机或另一个环境")
		}
		if p.ID != t.ID {
			if p.Phase == "online" {
				return p, errors.New("该主机已有已确认的节点身份")
			}
			// Reissuing for the same unfinished target does not rotate its local identity.
			p.ID, p.Phase, p.AgentSHA256, p.AllowHTTP = t.ID, "prepared", digest, allowHTTP
			if err = SaveProfile(dir, p); err != nil {
				return p, err
			}
		}
		if p.AgentSHA256 != digest {
			return p, errors.New("本机程序与接入时的发行摘要不同，请使用对应版本")
		}
	}
	if p.Phase == "online" {
		current, err := postEnrollment(ctx, p.Server, agentproto.EnrollObservePath, p.NodeID, p.Credential, agentproto.EnrollObserve{ID: p.ID, Name: p.Name, Address: p.Address, AgentSHA256: digest})
		if err != nil {
			return p, err
		}
		if err = matchEnrollmentRecord(p, current); err != nil {
			return p, err
		}
		if current.Status != "online" {
			return p, errors.New("当前接入身份尚未由平台确认")
		}
		return p, nil
	}
	rec, err := postEnrollment(ctx, p.Server, agentproto.EnrollClaimPath, "", t.Token, agentproto.EnrollClaim{ID: p.ID, Name: p.Name, Address: p.Address, CredentialHash: DigestText(p.Credential), AgentSHA256: digest})
	if err != nil {
		return p, err
	}
	if err = matchEnrollmentRecord(p, rec); err != nil {
		return p, err
	}
	if rec.Status != "claimed" && rec.Status != "online" {
		return p, errors.New("平台尚未认领该接入申请")
	}
	// Only the running child may publish online locally, including after a lost ACK.
	p.Phase = "claimed"
	err = SaveProfile(dir, p)
	return p, err
}

func postEnrollment(ctx context.Context, origin, path, node, secret string, body any) (agentproto.EnrollRecord, error) {
	var receipt agentproto.EnrollRecord
	encoded, err := json.Marshal(body)
	if err != nil {
		return receipt, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+path, bytes.NewReader(encoded))
	if err != nil {
		return receipt, errors.New("接入服务地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	if node != "" {
		req.Header.Set("X-Node-ID", node)
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10}
	client := http.Client{Transport: transport, Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer transport.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		return receipt, fmt.Errorf("无法连接登记的接入服务: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		reason := "接入服务暂不可用"
		switch res.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			reason = "接入身份或签发权限已失效"
		case http.StatusConflict:
			reason = "主机身份、已认领凭据或本机发行版本与登记不一致"
		case http.StatusGone:
			reason = "接入票据已过期或撤销，请从所属环境重新签发"
		}
		return receipt, fmt.Errorf("%s（响应状态码 HTTP %d）", reason, res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<10+1))
	if err != nil || len(data) > 16<<10 || json.Unmarshal(data, &receipt) != nil {
		return receipt, errors.New("接入服务返回了无效的回执")
	}
	return receipt, nil
}

func ApplyProfile(opts *agenttr.Options) (enrollmentProfile, error) {
	var p enrollmentProfile
	dir, err := Directory(opts.EnrollmentDir)
	if err != nil {
		return p, err
	}
	p, err = ReadProfile(dir)
	if err != nil {
		return p, err
	}
	if p.Phase == "prepared" {
		return p, errors.New("节点尚未完成首次接入认领")
	}
	if opts.NodeID != "" && opts.NodeID != p.NodeID || opts.Token != "" && opts.Token != p.Credential || opts.ServerURL != "" && strings.TrimRight(opts.ServerURL, "/") != p.Server {
		return p, errors.New("已有启动参数与本机接入身份冲突")
	}
	opts.EnrollmentDir, opts.ServerURL, opts.NodeID, opts.Token, opts.AllowInsecureHTTP = dir, p.Server, p.NodeID, p.Credential, p.AllowHTTP
	if opts.Root == "" {
		opts.Root = filepath.Join(dir, "releases")
	}
	return p, nil
}

func Confirm(ctx context.Context, dir string, p enrollmentProfile) error {
	if p.Phase == "online" {
		return nil
	}
	if err := VerifyHost(p.Name, p.Address); err != nil {
		return err
	}
	digest, err := CurrentAgentDigest()
	if err != nil {
		return err
	}
	if digest != p.AgentSHA256 {
		return errors.New("启动中的 Agent 与领用版本摘要不一致")
	}
	rec, err := postEnrollment(ctx, p.Server, agentproto.EnrollObservePath, p.NodeID, p.Credential, agentproto.EnrollObserve{ID: p.ID, Name: p.Name, Address: p.Address, AgentSHA256: digest})
	if err != nil {
		return err
	}
	if err = matchEnrollmentRecord(p, rec); err != nil {
		return err
	}
	if rec.Status != "online" {
		return errors.New("本机 Agent 启动结果尚未得到平台确认")
	}
	lock, err := agenttr.LockNodeDirectory(dir, ".enrollment.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := ReadProfile(dir)
	if err != nil {
		return err
	}
	if current != p {
		return errors.New("节点接入身份已变化")
	}
	p.Phase = "online"
	return SaveProfile(dir, p)
}

func installEnrollmentExecutable(directory, want string) (string, error) {
	name := filepath.Join(directory, "hiops-agent")
	if f, err := agenttr.OpenManagedFile(name, agenttr.MaxProvisionBinarySize); err == nil {
		got, e := agenttr.ProvisionDigest(f)
		info, statErr := f.Stat()
		f.Close()
		if e != nil || statErr != nil || got != want || info.Mode().Perm() != 0700 {
			return "", errors.New("状态目录中的 Agent 发行文件与当前接入不匹配")
		}
		return name, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	source, err := os.Open("/proc/self/exe")
	if err != nil {
		return "", err
	}
	defer source.Close()
	temp, err := os.CreateTemp(directory, ".agent-*")
	if err != nil {
		return "", err
	}
	defer func() { temp.Close(); os.Remove(temp.Name()) }()
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(temp, sum), io.LimitReader(source, agenttr.MaxProvisionBinarySize+1))
	if err != nil || n == 0 || n > agenttr.MaxProvisionBinarySize || hex.EncodeToString(sum.Sum(nil)) != want {
		return "", errors.New("安装本机 Agent 时发行摘要不符")
	}
	if err = temp.Chmod(0700); err == nil {
		err = temp.Sync()
	}
	if err != nil {
		return "", err
	}
	if err = temp.Close(); err != nil {
		return "", err
	}
	// Link does not replace an independent installation made concurrently.
	if err = os.Link(temp.Name(), name); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err = agenttr.SyncDirectory(directory); err != nil {
		return "", err
	}
	return installEnrollmentExecutable(directory, want)
}

// These values are local operator paths. Quote them for systemd's ExecStart
// grammar and neutralize systemd's variable/specifier expansion.
func UnitArg(path string) string {
	return strconv.Quote(strings.NewReplacer("%", "%%", "$", "$$").Replace(path))
}

func UnitContents(dir, program, scope, target string) ([]byte, error) {
	if strings.ContainsAny(dir, "*?[]") {
		return nil, errors.New("用于 systemd 接入的状态目录不能含文件通配符")
	}
	// EnvironmentFile consumes a single absolute path and retains interior
	// spaces. ExecStart uses systemd's command argument syntax instead.
	envFile := strings.ReplaceAll(filepath.Join(dir, "agent.env"), "%", "%%")
	content := fmt.Sprintf(`[Unit]
Description=Hand Infra OPS enrolled Linux agent
After=network-online.target

[Service]
Type=exec
Environment=HIOPS_AGENT_SYSTEMD_SCOPE=%s
Environment=HIOPS_AGENT_REPORT_INVENTORY=1
EnvironmentFile=-%s
ExecStart=%s --enrollment-state %s
Restart=on-failure
RestartSec=4s
UMask=0077

[Install]
WantedBy=%s
`, scope, envFile, UnitArg(program), UnitArg(dir), target)
	return []byte(content), nil
}

func installEnrollmentService(ctx context.Context, dir string, p enrollmentProfile, system bool, output io.Writer) error {
	binary, err := installEnrollmentExecutable(dir, p.AgentSHA256)
	if err != nil {
		return err
	}
	// Stable per (server,node), not influenced by form text or host-supplied shell.
	unit := "hiops-agent-" + DigestText(p.Server + "\x00" + p.NodeID)[:24] + ".service"
	scope, target, unitDir := "user", "default.target", ""
	if system {
		scope, target, unitDir = "system", "multi-user.target", "/etc/systemd/system"
	} else {
		base, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		unitDir = filepath.Join(base, "systemd", "user")
	}
	if err = os.MkdirAll(unitDir, 0700); err != nil {
		return err
	}
	contents, err := UnitContents(dir, binary, scope, target)
	if err != nil {
		return err
	}
	if err = InstallUnit(unitDir, unit, contents); err != nil {
		return err
	}
	// A failed manager invocation leaves the same private binary and resumable
	// claim. Replaying the operator's request can finish the service installation.
	run := func(args ...string) error {
		cmd := exec.CommandContext(ctx, agenttr.SystemProgram("systemctl"), append([]string{"--" + scope, "--no-pager", "--no-ask-password"}, args...)...)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("本机 systemd 未完成 %s（范围 %s，单元 %s）", args[0], scope, unit)
		}
		return nil
	}
	if err = run("daemon-reload"); err != nil {
		if !system {
			// CentOS 7 不带用户级 systemd，直接用 su、sudo 切过来的账号也连不上。
			return fmt.Errorf("%w；本机可能没有用户级 systemd（如 CentOS 7），请用 root 执行并加 --system", err)
		}
		return err
	}
	if err = run("enable", "--now", "--", unit); err != nil {
		return err
	}
	if !system {
		EnableUserLinger(func(args ...string) error {
			return exec.CommandContext(ctx, agenttr.SystemProgram("loginctl"), append([]string{"--no-ask-password"}, args...)...).Run()
		}, output)
	}
	return nil
}

// EnableUserLinger keeps a user-level agent running after the operator logs
// out (N-08). Without linger, systemd stops every user unit with the last
// session. Failure does not undo the installation: the agent already runs, so
// the operator is told the one command that makes it survive logout.
func EnableUserLinger(run func(args ...string) error, output io.Writer) {
	if err := run("enable-linger"); err == nil {
		fmt.Fprintln(output, "已为当前用户开启 systemd linger，退出登录后 Agent 仍会运行。")
		return
	}
	name := "<用户名>"
	if current, err := user.Current(); err == nil && current.Username != "" {
		name = current.Username
	}
	fmt.Fprintf(output, "未能开启 systemd linger，退出登录后 Agent 会停止；请由管理员执行：sudo loginctl enable-linger %s\n", name)
}
func InstallUnit(dir, name string, contents []byte) error {
	// Create then link so an interrupted write is never visible to systemd.
	tmp, err := os.CreateTemp(dir, ".hiops-unit-*")
	if err != nil {
		return err
	}
	defer func() { tmp.Close(); os.Remove(tmp.Name()) }()
	if _, err = tmp.Write(contents); err == nil {
		err = tmp.Sync()
	}
	if err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	dest := filepath.Join(dir, name)
	err = os.Link(tmp.Name(), dest)
	if errors.Is(err, os.ErrExist) {
		previous, readErr := privateEnrollmentFile(dest, 32<<10)
		if readErr != nil || !bytes.Equal(previous, contents) {
			return errors.New("同名 systemd 单元已存在且内容不匹配")
		}
	} else if err != nil {
		return err
	}
	return agenttr.SyncDirectory(dir)
}
