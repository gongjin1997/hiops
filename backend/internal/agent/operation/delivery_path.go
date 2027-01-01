package operation

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Walk an already validated absolute path, pinning each directory. Links in
// the existing part are resolved first; never chmod an existing directory.
// Keep the final parent open for the temporary file, checks and atomic rename.
func openDeliveryParent(path string) (*os.Root, string, error) {
	path, err := resolveDeliveryPath(path)
	if err != nil {
		return nil, "", err
	}
	parent, err := os.OpenRoot("/")
	if err != nil {
		return nil, "", err
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(filepath.Dir(path), "/"), "/") {
		if part == "" {
			continue
		}
		child, e := openDeliveryDir(parent, part)
		parent.Close()
		if e != nil {
			return nil, "", e
		}
		parent = child
	}
	return parent, filepath.Base(path), nil
}

// resolveDeliveryPath follows symbolic links the way cp and mkdir -p do
// (D62): a target under /opt/app/current lands in the release it points to,
// and a linked file is replaced where the link points. Only the part that
// exists is resolved; the rest is created as plain directories.
func resolveDeliveryPath(target string) (string, error) {
	existing, rest := target, ""
	for {
		_, err := os.Lstat(existing)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return "", err
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = filepath.Dir(existing)
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", basicFileError("目标路径里的链接指向不存在的位置")
		}
		return "", err
	}
	return filepath.Join(resolved, rest), nil
}

func openDeliveryDir(parent *os.Root, part string) (*os.Root, error) {
	info, err := parent.Lstat(part)
	created := false
	if errors.Is(err, os.ErrNotExist) {
		err = parent.Mkdir(part, 0755)
		created = err == nil
		if !created && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		info, err = parent.Lstat(part)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, basicFileError("目标路径的上级不是普通目录")
	}
	child, err := parent.OpenRoot(part)
	if err != nil {
		return nil, err
	}
	actual, err := child.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		child.Close()
		return nil, basicFileError("目标目录已变化，请重新确认")
	}
	if created {
		// The node normally runs with umask 0077.
		if err := child.Chmod(".", 0755); err != nil {
			child.Close()
			return nil, err
		}
	}
	return child, nil
}

func deliveryError(err error, artifact bool) error {
	if artifact && errors.Is(err, syscall.ENOTDIR) {
		return basicFileError("制品暂存路径中有同名文件，请核对环境的制品暂存根目录及下级目录")
	}
	if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS) {
		name := strconv.Itoa(os.Geteuid())
		if u, e := user.LookupId(name); e == nil {
			name = u.Username
		}
		message := "节点程序账号 " + name + " 没有写权限"
		if artifact {
			message += "，请核对环境的制品暂存根目录及下级目录"
		}
		return basicFileError(message)
	}
	return err
}
