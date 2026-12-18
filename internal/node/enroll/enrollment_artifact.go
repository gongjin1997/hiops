package enroll

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

const maxEnrollmentAgentBytes = 128 << 20

// Open the installation's own executable. The handler takes no caller-supplied path.
func (s *Service) openEnrollmentAgent() (*os.File, int64, error) {
	name := s.EnrollmentAgentBinary
	if name == "" {
		program, err := os.Executable()
		if err != nil {
			return nil, 0, err
		}
		name = filepath.Join(filepath.Dir(program), "hiops-agent")
	}
	if !filepath.IsAbs(name) || filepath.Clean(name) != name {
		return nil, 0, errors.New("Agent 发行路径无效")
	}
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
func enrollmentExecutableDigest(file *os.File, size int64) (string, error) {
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(file, maxEnrollmentAgentBytes+1))
	if err != nil || n != size {
		return "", errors.New("读取本地 Agent 发行文件失败")
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
func (s *Service) enrollmentAgentDigest() (string, error) {
	file, size, err := s.openEnrollmentAgent()
	if err != nil {
		return "", err
	}
	defer file.Close()
	return enrollmentExecutableDigest(file, size)
}
func (s *Service) downloadEnrollmentAgent(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	file, size, err := s.openEnrollmentAgent()
	if err != nil {
		httpx.Fail(w, 503, "当前安装尚未提供可下载的 Go Agent 发行文件")
		return
	}
	defer file.Close()
	digest, err := enrollmentExecutableDigest(file, size)
	if err != nil {
		httpx.Fail(w, 503, "本地 Agent 发行文件无法校验")
		return
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", `attachment; filename="hiops-agent"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-HiOPS-Agent-SHA256", digest)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	httpx.AllowLongTransfer(w)
	_, _ = io.Copy(w, file)
}
