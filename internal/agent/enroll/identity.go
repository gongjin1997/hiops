package enroll

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const enrollmentProfileFile = "enrollment.json"

type enrollmentProfile struct {
	Version     int    `json:"version"`
	Server      string `json:"server"`
	ID          string `json:"id"`
	NodeID      string `json:"nodeId"`
	Name        string `json:"name"`
	Address     string `json:"address"`
	Environment string `json:"environment"`
	Credential  string `json:"credential"`
	AgentSHA256 string `json:"agentSHA256"`
	AllowHTTP   bool   `json:"allowHTTP,omitempty"`
	Phase       string `json:"phase"`
}

func Origin(raw string, allowHTTP bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || u.Path != "" && u.Path != "/" || u.RawPath != "" || u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("接入服务须提供完整的 HTTP(S) 源地址")
	}
	if u.Scheme == "http" && !allowHTTP {
		ip, err := netip.ParseAddr(u.Hostname())
		if !strings.EqualFold(u.Hostname(), "localhost") && (err != nil || !ip.IsLoopback()) {
			return "", errors.New("可信局域网使用 HTTP 时请明确指定 --allow-http，其他地址请使用 HTTPS")
		}
	}
	return u.Scheme + "://" + u.Host, nil
}
func privateEnrollmentFile(name string, limit int64) ([]byte, error) {
	f, err := transport.OpenManagedFile(name, limit)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("接入凭证文件须归当前用户所有且仅本人可读，请设置 chmod 600")
	}
	return io.ReadAll(io.LimitReader(f, limit+1))
}
func decodeEnrollmentJSON(raw []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(out) != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("接入 JSON 格式无效")
	}
	return nil
}
func DigestText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func readTicket(name string, stdin io.Reader, allowHTTP bool) (agentproto.EnrollTicket, error) {
	var t agentproto.EnrollTicket
	const bound = 16 << 10
	var raw []byte
	var err error
	if name != "" && name != "-" {
		raw, err = privateEnrollmentFile(name, bound)
	} else {
		if f, ok := stdin.(*os.File); ok {
			if st, statErr := f.Stat(); statErr == nil && st.Mode()&os.ModeCharDevice != 0 {
				return t, errors.New("请用 --ticket-file 读取私密接入文件，或通过管道传入完整 JSON")
			}
		}
		raw, err = io.ReadAll(io.LimitReader(stdin, bound+1))
	}
	if err != nil {
		return t, err
	}
	if len(raw) > bound {
		return t, errors.New("接入文件过大")
	}
	if err = decodeEnrollmentJSON(raw, &t); err != nil {
		return t, err
	}
	t.Server, err = Origin(t.Server, allowHTTP)
	if err != nil {
		return t, err
	}
	if t.Version != 1 || !transport.SafeComponent(t.ID, 128) || !transport.SafeComponent(t.NodeID, 128) || !transport.SafeComponent(t.Name, 253) || !transport.SafeComponent(t.Environment, 128) || t.ExpiresAt.IsZero() || len(t.Token) < 32 || len(t.Token) > 512 || strings.IndexFunc(t.Token, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return t, errors.New("接入文件缺少节点、有效期或一次性凭证")
	}
	if _, err = netip.ParseAddr(t.Address); err != nil {
		return t, errors.New("接入文件中的主机 IP 无效")
	}
	return t, nil
}

func Directory(input string) (string, error) {
	if !filepath.IsAbs(input) || filepath.Clean(input) != input || input == "/" || strings.ContainsAny(input, "\x00\r\n") {
		return "", errors.New("接入状态需要专用绝对目录")
	}
	dir, err := transport.EnsureRoot(input)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("接入状态目录须归当前用户所有且权限为 0700")
	}
	return dir, nil
}

func VerifyHost(name, address string) error {
	hostname, err := os.Hostname()
	if err != nil {
		return err
	}
	local := strings.TrimSuffix(strings.ToLower(hostname), ".")
	want := strings.TrimSuffix(strings.ToLower(name), ".")
	short, _, _ := strings.Cut(local, ".")
	if want != local && want != short {
		return errors.New("票据主机名与当前 Linux 主机不匹配")
	}
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Zone() != "" {
		return errors.New("主机登记地址无效")
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	for _, addr := range addrs {
		prefix, e := netip.ParsePrefix(addr.String())
		if e == nil && prefix.Addr().Unmap() == ip.Unmap() {
			return nil
		}
	}
	return errors.New("票据登记的地址不在本机网络接口上")
}

func newEnrollmentProfile(t agentproto.EnrollTicket, digest string, allowHTTP bool) (enrollmentProfile, error) {
	private := make([]byte, 32)
	if _, err := rand.Read(private); err != nil {
		return enrollmentProfile{}, err
	}
	return enrollmentProfile{Version: 1, Server: t.Server, ID: t.ID, NodeID: t.NodeID, Name: t.Name, Address: t.Address, Environment: t.Environment, Credential: hex.EncodeToString(private), AgentSHA256: digest, AllowHTTP: allowHTTP, Phase: "prepared"}, nil
}
func ReadProfile(dir string) (enrollmentProfile, error) {
	var p enrollmentProfile
	raw, err := privateEnrollmentFile(filepath.Join(dir, enrollmentProfileFile), 16<<10)
	if err != nil {
		return p, err
	}
	if err = decodeEnrollmentJSON(raw, &p); err != nil {
		return p, err
	}
	if p.Version != 1 || !transport.SafeComponent(p.ID, 128) || !transport.SafeComponent(p.NodeID, 128) || !transport.SafeComponent(p.Name, 253) || !transport.SafeComponent(p.Environment, 128) || !transport.LowercaseDigest(p.Credential) || !transport.LowercaseDigest(p.AgentSHA256) || p.Phase != "prepared" && p.Phase != "claimed" && p.Phase != "online" {
		return p, errors.New("节点接入状态无效")
	}
	if _, err = Origin(p.Server, p.AllowHTTP); err != nil {
		return p, err
	}
	return p, nil
}

func SaveProfile(dir string, p enrollmentProfile) error {
	content, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return writeEnrollmentFile(dir, enrollmentProfileFile, content, 0600)
}
func writeEnrollmentFile(dir, name string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(dir, ".enrollment-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	closed := f.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	return transport.SyncDirectory(dir)
}
func matchEnrollmentRecord(p enrollmentProfile, r agentproto.EnrollRecord) error {
	ip1, e1 := netip.ParseAddr(p.Address)
	ip2, e2 := netip.ParseAddr(r.Address)
	if r.ID != p.ID || r.NodeID != p.NodeID || r.Name != p.Name || r.Environment != p.Environment || e1 != nil || e2 != nil || ip1.Unmap() != ip2.Unmap() {
		return errors.New("平台返回的接入回执与登记主机不一致")
	}
	return nil
}
func CurrentAgentDigest() (string, error) {
	f, err := os.Open("/proc/self/exe")
	if err != nil {
		return "", fmt.Errorf("读取本机 hiops-agent: %w", err)
	}
	defer f.Close()
	return transport.ProvisionDigest(f)
}
