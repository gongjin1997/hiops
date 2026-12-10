package sqlstep

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// MaxScriptBytes bounds one script file.
const MaxScriptBytes = 4 << 20

// ReadScript reads a script file from the kit mount. os.Root refuses ".."
// and symbolic links that lead outside the mount; filepath.Clean plus a
// prefix check, as used today, follows such links.
func ReadScript(kitRoot, name string) ([]byte, error) {
	root, err := os.OpenRoot(kitRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("SQL 文件不可读：%w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("SQL 文件不是普通文件")
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxScriptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxScriptBytes {
		return nil, errors.New("SQL 文件超过大小上限")
	}
	return data, nil
}
