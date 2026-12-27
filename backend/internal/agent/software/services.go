package software

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/agent/transport"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const maxServicePolicies = 128

var serviceUnitPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,100}(@[A-Za-z0-9][A-Za-z0-9_.-]{0,100})?\.service$`)

type ServiceKey struct{ Application, Environment string }

type ServicePolicy struct {
	Application             string                 `json:"application"`
	Environment             string                 `json:"environment"`
	Unit                    string                 `json:"unit"`
	HealthURL               string                 `json:"healthURL"`
	RestartSeconds          int                    `json:"restartTimeoutSeconds"`
	HealthSeconds           int                    `json:"healthTimeoutSeconds"`
	Package                 *SoftwarePackagePolicy `json:"package,omitempty"`
	HealthCAFile            string                 `json:"healthCAFile,omitempty"`
	HealthAuthorizationFile string                 `json:"healthAuthorizationFile,omitempty"`
}

func (p ServicePolicy) Key() ServiceKey { return ServiceKey{p.Application, p.Environment} }

func (p ServicePolicy) restartTimeout() time.Duration {
	return time.Duration(p.RestartSeconds) * time.Second
}

func (p ServicePolicy) healthTimeout() time.Duration {
	return time.Duration(p.HealthSeconds) * time.Second
}

func ReadServicePolicies(path string) (map[ServiceKey]ServicePolicy, error) {
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("服务策略须使用已规范化的绝对路径")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, errors.New("服务策略路径不可用或经过符号链接")
	}
	const maxBytes = 64 << 10
	file, err := transport.OpenManagedFile(path, maxBytes)
	if err != nil {
		return nil, fmt.Errorf("读取服务策略: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 && stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0022 != 0 {
		return nil, errors.New("服务策略须由 root 或节点代理账户拥有，且组和其他用户不可写")
	}
	var input struct {
		Services *[]ServicePolicy `json:"services"`
	}
	decoder := json.NewDecoder(io.LimitReader(file, maxBytes+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return nil, errors.New("服务策略 JSON 无效")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF || input.Services == nil || len(*input.Services) > maxServicePolicies {
		return nil, errors.New("服务策略须提供至多 128 项 services，且只含一个 JSON 对象")
	}
	policies := make(map[ServiceKey]ServicePolicy, len(*input.Services))
	units := make(map[string]bool, len(*input.Services))
	for i, policy := range *input.Services {
		if err := ValidateServicePolicy(&policy); err != nil {
			return nil, fmt.Errorf("第 %d 项控制策略: %w", i+1, err)
		}
		if _, exists := policies[policy.Key()]; exists || units[policy.Unit] {
			return nil, fmt.Errorf("第 %d 项应用环境或服务单元重复", i+1)
		}
		policies[policy.Key()] = policy
		units[policy.Unit] = true
	}
	return policies, nil
}

func ValidateServicePolicy(p *ServicePolicy) error {
	if !transport.ApplicationPattern.MatchString(p.Application) || !transport.SafeComponent(p.Environment, 80) || !serviceUnitPattern.MatchString(p.Unit) {
		return errors.New("应用、环境或服务单元名称无效")
	}
	health, err := url.Parse(p.HealthURL)
	if err != nil || len(p.HealthURL) > 512 || health.Scheme != "http" && health.Scheme != "https" || health.User != nil ||
		health.RawQuery != "" || health.ForceQuery || strings.Contains(p.HealthURL, "#") || health.Opaque != "" {
		return errors.New("健康检查须为无嵌入认证和查询参数的本机或局域网 HTTP(S) URL")
	}
	port, portErr := strconv.Atoi(health.Port())
	if ip := net.ParseIP(health.Hostname()); !healthAddressAllowed(ip) || portErr != nil || port < 1 || port > 65535 {
		return errors.New("健康检查须指定本机回环或局域网私有 IP 字面量和端口")
	}
	if p.RestartSeconds == 0 {
		p.RestartSeconds = 10
	}
	if p.HealthSeconds == 0 {
		p.HealthSeconds = 15
	}
	// N-06: each timeout may now be up to 60 seconds, but both run inside one
	// 75-second release lease, so together they must leave room for the switch.
	if p.RestartSeconds < 1 || p.RestartSeconds > maxServiceStepSeconds || p.HealthSeconds < 1 || p.HealthSeconds > maxServiceStepSeconds ||
		p.RestartSeconds+p.HealthSeconds > maxServiceStepSeconds {
		return errors.New("服务重启及健康检查超时须各在 1 至 60 秒之间，且合计不超过 60 秒")
	}
	for _, localFile := range []string{p.HealthCAFile, p.HealthAuthorizationFile} {
		if localFile != "" && (health.Scheme != "https" || !filepath.IsAbs(localFile) || filepath.Clean(localFile) != localFile) {
			return errors.New("健康检查的证书及认证文件须用本地绝对路径并启用 HTTPS")
		}
	}
	return validateSoftwarePackagePolicy(p.Package)
}

type UnitController interface {
	state(context.Context, string) (string, error)
	Restart(context.Context, string) error
	stop(context.Context, string) error
}

type SystemdController struct {
	scope string
	run   func(context.Context, ...string) ([]byte, error)
}

func localSystemd() (SystemdController, error) {
	scope, env, err := SystemdLaunchEnvironment(os.Getenv)
	if err != nil {
		return SystemdController{}, err
	}
	return SystemdController{scope: scope, run: func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, transport.SystemProgram("systemctl"), args...)
		cmd.Env = env
		return cmd.Output()
	}}, nil
}

func SystemdLaunchEnvironment(getenv func(string) string) (string, []string, error) {
	scope := getenv("HIOPS_AGENT_SYSTEMD_SCOPE")
	env := []string{"LANG=C", "SYSTEMD_PAGER=", "SYSTEMD_COLORS=0"}
	switch scope {
	case "", "system":
		return "--system", env, nil
	case "user":
		runtimeDir := getenv("XDG_RUNTIME_DIR")
		if !filepath.IsAbs(runtimeDir) || filepath.Clean(runtimeDir) != runtimeDir || runtimeDir == "/" ||
			strings.ContainsAny(runtimeDir, "\r\n") {
			return "", nil, errors.New("用户级 systemd 须配置有效的 XDG_RUNTIME_DIR")
		}
		env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
		if address := getenv("DBUS_SESSION_BUS_ADDRESS"); address != "" {
			bus, ok := strings.CutPrefix(address, "unix:path=")
			if !ok || filepath.Clean(bus) != bus || !strings.HasPrefix(bus, runtimeDir+"/") ||
				strings.ContainsAny(bus, ",;\r\n") {
				return "", nil, errors.New("用户级 systemd 总线须使用本地运行目录内的 Unix 套接字")
			}
			env = append(env, "DBUS_SESSION_BUS_ADDRESS="+address)
		}
		return "--user", env, nil
	default:
		return "", nil, errors.New("HIOPS_AGENT_SYSTEMD_SCOPE 仅接受 system 或 user")
	}
}

func (s SystemdController) call(ctx context.Context, args ...string) ([]byte, error) {
	if len(args) < 2 || !serviceUnitPattern.MatchString(args[len(args)-1]) {
		return nil, errors.New("服务单元名称无效")
	}
	scope := s.scope
	if scope == "" {
		scope = "--system"
	}
	return s.run(ctx, append([]string{scope, "--no-ask-password", "--no-pager"}, args...)...)
}

func (s SystemdController) state(ctx context.Context, unit string) (string, error) {
	check, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	output, err := s.call(check, "show", "--property=Id,LoadState,ActiveState", "--", unit)
	if err != nil {
		return "", errors.New("读取本地服务状态失败")
	}
	values := make(map[string]string, 3)
	for _, line := range strings.Split(string(output), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok && (key == "Id" || key == "LoadState" || key == "ActiveState") {
			values[key] = value
		}
	}
	if values["Id"] != unit || values["LoadState"] != "loaded" || values["ActiveState"] == "" {
		return "", errors.New("所配置的本地服务单元不可用")
	}
	return values["ActiveState"], nil
}

func (s SystemdController) Restart(ctx context.Context, unit string) error {
	_, err := s.call(ctx, "restart", "--", unit)
	return err
}

func (s SystemdController) stop(ctx context.Context, unit string) error {
	_, err := s.call(ctx, "stop", "--", unit)
	return err
}

// maxServiceStepSeconds bounds restart plus health wait so both fit in the
// release lease the server grants for one activation.
const maxServiceStepSeconds = 60

// healthAddressAllowed admits loopback and private LAN addresses (N-06), so a
// service fronted by a local proxy or bound to the host's LAN IP can be checked.
func healthAddressAllowed(ip net.IP) bool {
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

func LocalHealthClient() *http.Client {
	return localHealthClientWithRoots(nil)
}

func localHealthClientWithRoots(roots *x509.CertPool) *http.Client {
	dial := net.Dialer{Timeout: time.Second}
	return &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				host, _, err := net.SplitHostPort(address)
				if err != nil || !healthAddressAllowed(net.ParseIP(host)) {
					return nil, errors.New("健康检查连接必须留在本机或局域网私有地址")
				}
				return dial.DialContext(ctx, network, address)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       time.Second,
	}
}

var errServiceRestart = errors.New("本地服务重启未确认")
var errServiceHealth = errors.New("本地服务业务健康检查未通过")

func (a *Manager) RestartAndCheck(ctx context.Context, policy ServicePolicy) error {
	restart, stop := context.WithTimeout(ctx, policy.restartTimeout())
	err := a.Units.Restart(restart, policy.Unit)
	stop()
	if err != nil || ctx.Err() != nil {
		return errServiceRestart
	}
	health, cancel := context.WithTimeout(ctx, policy.healthTimeout())
	defer cancel()
	client, authorization, err := a.HealthProbeClient(policy)
	if err != nil {
		return errServiceHealth
	}
	for {
		if probeServiceHealth(health, client, policy, authorization) {
			if state, err := a.Units.state(health, policy.Unit); err == nil && state == "active" {
				return nil
			}
		}
		if !waitForServiceHealth(health) {
			return errServiceHealth
		}
	}
}

func probeServiceHealth(ctx context.Context, client *http.Client, policy ServicePolicy, authorization string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, policy.HealthURL, nil)
	if err != nil {
		return false
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	reply, err := client.Do(req)
	if err != nil {
		return false
	}
	defer reply.Body.Close()
	if reply.StatusCode < 200 || reply.StatusCode >= 300 {
		return false
	}
	if policy.Package != nil && policy.Package.Format == SoftwareElasticTar && req.URL.Path == "/_cluster/health" {
		return elasticHealthReady(reply.Body)
	}
	return true
}

func waitForServiceHealth(ctx context.Context) bool {
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (a *Manager) HealthProbeClient(policy ServicePolicy) (*http.Client, string, error) {
	client := a.Health
	if policy.HealthCAFile != "" {
		pem, err := readHealthMaterial(policy.HealthCAFile, 64<<10, false)
		if err != nil {
			return nil, "", errServiceHealth
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, "", errServiceHealth
		}
		client = localHealthClientWithRoots(roots)
	}
	if policy.HealthAuthorizationFile == "" {
		return client, "", nil
	}
	bytes, err := readHealthMaterial(policy.HealthAuthorizationFile, 4096, true)
	if err != nil {
		return nil, "", errServiceHealth
	}
	authorization := strings.TrimSuffix(strings.TrimSuffix(string(bytes), "\n"), "\r")
	scheme, token, ok := strings.Cut(authorization, " ")
	if !ok || scheme == "" || token == "" || strings.TrimSpace(authorization) != authorization ||
		strings.IndexFunc(authorization, func(c rune) bool { return c < ' ' || c > '~' }) >= 0 {
		return nil, "", errServiceHealth
	}
	return client, authorization, nil
}

func readHealthMaterial(path string, limit int64, private bool) ([]byte, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, errServiceHealth
	}
	file, err := transport.OpenManagedFile(path, limit)
	if err != nil {
		return nil, errServiceHealth
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !trustedSoftwareFile(info) || private && info.Mode().Perm()&0077 != 0 {
		return nil, errServiceHealth
	}
	return io.ReadAll(io.LimitReader(file, limit))
}

func elasticHealthReady(body io.Reader) bool {
	data, err := io.ReadAll(io.LimitReader(body, (32<<10)+1))
	if err != nil || len(data) > 32<<10 {
		return false
	}
	var health struct {
		Status   string `json:"status"`
		TimedOut *bool  `json:"timed_out"`
	}
	return json.Unmarshal(data, &health) == nil && health.TimedOut != nil && !*health.TimedOut &&
		(health.Status == "yellow" || health.Status == "green")
}
