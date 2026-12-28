package enroll

import (
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

const maxEnrollmentAgentBytes = 128 << 20

// 平台能分发的 CPU 架构，名称同 Go 的 GOARCH。
var enrollmentArchitectures = map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}

var errEnrollmentArchitecture = errors.New("平台没有这种 CPU 架构的 hiops-agent")

// AgentBuild 是平台能发给主机的一份 hiops-agent。
type AgentBuild struct {
	Arch   string `json:"arch" label:"CPU 架构" desc:"amd64 即 x86_64，arm64 即 aarch64" enum:"amd64,arm64" required:"true"`
	SHA256 string `json:"sha256" label:"程序 SHA-256 摘要" required:"true"`
	Size   int64  `json:"sizeBytes" label:"程序大小（字节）" required:"true"`
}

type AgentBuildList struct {
	Items []AgentBuild `json:"items" label:"可下载的节点程序" required:"true"`
}

func validEnrollmentArchitecture(arch string) bool {
	_, known := enrollmentArchitectures[arch]
	return arch == "" || known
}

// 主程序由 server.agent_binary 指定，默认取平台程序同目录的 hiops-agent。
// 其他架构的程序放在它旁边，文件名加 -linux-<架构>。请求里不能带路径。
func (s *Service) enrollmentAgentPath() (string, error) {
	name := s.EnrollmentAgentBinary
	if name == "" {
		program, err := os.Executable()
		if err != nil {
			return "", err
		}
		name = filepath.Join(filepath.Dir(program), "hiops-agent")
	}
	if !filepath.IsAbs(name) || filepath.Clean(name) != name {
		return "", errors.New("Agent 发行路径无效")
	}
	return name, nil
}

func openEnrollmentFile(name string) (*os.File, int64, error) {
	fd, err := syscall.Open(name, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	file := os.NewFile(uintptr(fd), name)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > maxEnrollmentAgentBytes || info.Mode().Perm()&0022 != 0 {
		file.Close()
		return nil, 0, errors.New("本地 Agent 发行文件无效")
	}
	return file, info.Size(), nil
}

// openEnrollmentAgent 按架构打开程序；不指定架构时就是主程序。
// 架构只看程序文件头，不看文件名，放错文件也不会发给不对的主机。
func (s *Service) openEnrollmentAgent(arch string) (*os.File, int64, error) {
	name, err := s.enrollmentAgentPath()
	if err != nil {
		return nil, 0, err
	}
	if arch == "" {
		return openEnrollmentFile(name)
	}
	machine, known := enrollmentArchitectures[arch]
	if !known {
		return nil, 0, errEnrollmentArchitecture
	}
	for _, candidate := range []string{name, name + "-linux-" + arch} {
		file, size, err := openEnrollmentFile(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		if program, err := elf.NewFile(file); err == nil && program.Machine == machine {
			return file, size, nil
		}
		file.Close()
	}
	return nil, 0, errEnrollmentArchitecture
}

func enrollmentExecutableDigest(file *os.File, size int64) (string, error) {
	digest := sha256.New()
	n, err := io.Copy(digest, io.NewSectionReader(file, 0, maxEnrollmentAgentBytes+1))
	if err != nil || n != size {
		return "", errors.New("读取本地 Agent 发行文件失败")
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (s *Service) enrollmentAgentBuild(arch string) (AgentBuild, error) {
	file, size, err := s.openEnrollmentAgent(arch)
	if err != nil {
		return AgentBuild{}, err
	}
	defer file.Close()
	digest, err := enrollmentExecutableDigest(file, size)
	return AgentBuild{Arch: arch, SHA256: digest, Size: size}, err
}

func (s *Service) listEnrollmentAgents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, perm.LevelRead); !ok {
		return
	}
	out := AgentBuildList{Items: []AgentBuild{}}
	for _, arch := range []string{"amd64", "arm64"} {
		build, err := s.enrollmentAgentBuild(arch)
		if errors.Is(err, errEnrollmentArchitecture) {
			continue
		}
		if err != nil {
			httpx.Fail(w, 503, "本地 hiops-agent 发行文件无法校验")
			return
		}
		out.Items = append(out.Items, build)
	}
	httpx.WriteJSON(w, 200, out)
}

func (s *Service) downloadEnrollmentAgent(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, perm.LevelRead); !ok {
		return
	}
	arch := r.URL.Query().Get("arch")
	if !validEnrollmentArchitecture(arch) {
		httpx.Fail(w, 400, "CPU 架构仅支持 amd64 或 arm64")
		return
	}
	file, size, err := s.openEnrollmentAgent(arch)
	if errors.Is(err, errEnrollmentArchitecture) {
		httpx.Fail(w, 404, "当前安装没有这种 CPU 架构的 hiops-agent")
		return
	}
	if err != nil {
		httpx.Fail(w, 503, "当前安装尚未提供可下载的 hiops-agent 发行文件")
		return
	}
	defer file.Close()
	digest, err := enrollmentExecutableDigest(file, size)
	if err != nil {
		httpx.Fail(w, 503, "本地 hiops-agent 发行文件无法校验")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", `attachment; filename="hiops-agent"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-HiOPS-Agent-SHA256", digest)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	httpx.AllowLongTransfer(w)
	_, _ = io.Copy(w, io.NewSectionReader(file, 0, size))
}
