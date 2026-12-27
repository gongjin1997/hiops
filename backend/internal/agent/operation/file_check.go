package operation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

// runNodeFileCheck 只读地核对一个文件的 SHA-256。路径规则和文件分发一致：
// 收发目录前缀下的路径落到本环境的收发目录，其他绝对路径按本机路径读，链接先解析。
// 只回答一致、不一致、不存在，或没核对成的原因，不回传内容和实际摘要。
func (a *Runner) runNodeFileCheck(ctx context.Context, w *agentproto.OperationWork, spec *agentproto.ServiceCheckWork, res *agentproto.ServiceCheckResult) {
	f, err := a.openCheckedFile(w, spec.FilePath)
	if err == nil {
		defer f.Close()
		var info os.FileInfo
		if info, err = f.Stat(); err == nil && !info.Mode().IsRegular() {
			err = basicFileError("目标路径不是普通文件")
		}
	}
	hash := sha256.New()
	if err == nil {
		_, err = io.Copy(hash, contextReader{ctx, f})
	}
	var known basicFileError
	switch {
	case err == nil && hex.EncodeToString(hash.Sum(nil)) == spec.FileSHA256:
		res.Verdict, res.FileState, res.Message = agentproto.CheckVerdictPassed, agentproto.FileStateMatch, "文件一致"
	case err == nil:
		res.FileState, res.Message = agentproto.FileStateMismatch, "文件不一致"
	case errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		res.FileState, res.Message = agentproto.FileStateMissing, "目标文件不存在"
	case isTimeoutError(ctx, err):
		res.Verdict, res.Message = agentproto.CheckVerdictTimeout, "文件没有在时限内读完"
	case errors.Is(err, os.ErrPermission):
		res.Message = "节点程序账号没有读取这个文件的权限"
	case errors.As(err, &known):
		res.Message = known.Error()
	default:
		// 系统错误可能带本机安装目录，不外传。
		res.Message = "读取目标文件失败"
	}
}

func (a *Runner) openCheckedFile(w *agentproto.OperationWork, name string) (*os.File, error) {
	// O_NONBLOCK：目标是命名管道时立即返回，不会一直等写入方。
	const flags = os.O_RDONLY | syscall.O_NONBLOCK
	prefix, base, err := a.exchangeLocation()
	if err != nil {
		return nil, err
	}
	if rest, inside := strings.CutPrefix(name, prefix+"/"); inside {
		if !transport.SafeComponent(w.Application, 128) || !transport.SafeComponent(w.Environment, 128) {
			return nil, basicFileError("环境或节点文件路径无效")
		}
		root, err := os.OpenRoot(filepath.Join(base, w.Application, w.Environment))
		if err != nil {
			return nil, err
		}
		defer root.Close()
		return root.OpenFile(filepath.FromSlash(rest), flags, 0)
	}
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil {
		return nil, err
	}
	for _, system := range []string{"/proc", "/sys", "/dev"} {
		if resolved == system || strings.HasPrefix(resolved, system+"/") {
			return nil, basicFileError("目标路径不是普通文件")
		}
	}
	return os.OpenFile(resolved, flags|syscall.O_NOFOLLOW, 0)
}

// contextReader 让读大文件也能按时停下。
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
