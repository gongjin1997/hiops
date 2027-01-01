package transport

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const (
	MaxConfig              = 1 << 20
	ProvisionBootNonce     = "HIOPS_AGENT_PROVISION_BOOT_NONCE"
	ProvisionExecFD        = "HIOPS_AGENT_PROVISION_EXEC_FD"
	ProvisionBootDirectory = "HIOPS_AGENT_PROVISION_BOOT_DIR"
)

var ApplicationPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func SafeComponent(value string, limit int) bool {
	return len(value) > 0 && len(value) <= limit && utf8.ValidString(value) && value != "." && value != ".." && !strings.ContainsAny(value, `/\`) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func LowercaseDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && strings.ToLower(value) == value
}

func EnsureRoot(raw string) (string, error) {
	root, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	if root == string(filepath.Separator) {
		return "", errors.New("安装目录必须是专用目录")
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if resolved != root {
		return "", errors.New("安装目录不能通过符号链接访问")
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return "", errors.New("安装目录不能由其他用户写入")
	}
	return root, nil
}

func LockRoot(root string) (*os.File, error) {
	return LockNodeDirectory(root, ".hiops-agent.lock")
}

func LockNodeDirectory(root, name string) (*os.File, error) {
	path := filepath.Join(root, name)
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, errors.New("安装目录已由另一个节点代理使用")
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("节点代理锁文件无效")
	}
	return file, nil
}

func ManagedDirectory(parent, component string) (string, error) {
	path := filepath.Join(parent, component)
	mkdirErr := os.Mkdir(path, 0700)
	if mkdirErr != nil && !errors.Is(mkdirErr, os.ErrExist) {
		return "", mkdirErr
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return "", errors.New("安装目录层级不受代理控制")
	}
	if mkdirErr == nil {
		if err = SyncDirectory(parent); err != nil {
			return "", err
		}
	}
	return path, nil
}

func OpenManagedFile(path string, maximum int64) (*os.File, error) {
	return openRegular(path, &maximum)
}

// OpenPayload checks the file type and forbids symlinks. Payload length and
// digest are checked while streaming, independently of config parser limits.
func OpenPayload(path string) (*os.File, error) { return openRegular(path, nil) }

func openRegular(path string, maximum *int64) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || (maximum != nil && info.Size() > *maximum) {
		file.Close()
		return nil, errors.New("本地文件无效")
	}
	return file, nil
}

func ReadManagedFile(path string, max int64) ([]byte, error) {
	f, err := OpenManagedFile(path, max)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max+1))
}

func WriteFileSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func SyncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func ReadJSON(path string, into any) error {
	raw, err := ReadManagedFile(path, 8<<10)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

func WriteJSON(path string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".activation-write-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(raw)
	if err == nil {
		err = temp.Sync()
	}
	closed := temp.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	return SyncDirectory(dir)
}

func ProvisionDigest(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 {
		return "", errors.New("节点发行文件类型或大小无效")
	}
	sum := sha256.New()
	size, err := io.Copy(sum, file)
	if err != nil {
		return "", err
	}
	if size != info.Size() {
		return "", errors.New("节点发行文件读取期间发生变更")
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// SystemProgram 返回系统程序的绝对路径，只认 /usr/bin 和 /bin，不查 PATH。
// Ubuntu 18.04、Debian 10 及更早的系统没有合并这两个目录，systemctl、loginctl、uname 只在 /bin。
func SystemProgram(name string) string { return FindProgram(name, "/usr/bin", "/bin") }

// FindProgram 按顺序找第一个存在的程序；都没有就返回第一个目录下的路径，让调用方报“找不到”。
func FindProgram(name string, directories ...string) string {
	for _, directory := range directories {
		file := filepath.Join(directory, name)
		if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() {
			return file
		}
	}
	return filepath.Join(directories[0], name)
}
