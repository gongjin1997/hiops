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

// Walk an already validated absolute path, pinning each directory. Do not
// follow a symlink into another tree, or chmod an existing directory. Keep
// the final parent open for the temporary file, checks and atomic rename.
func openDeliveryParent(path string) (*os.Root, string, error) {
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

func deliveryError(err error) error {
	if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS) {
		name := strconv.Itoa(os.Geteuid())
		if u, e := user.LookupId(name); e == nil {
			name = u.Username
		}
		return basicFileError("节点程序账号 " + name + " 没有写权限")
	}
	return err
}
