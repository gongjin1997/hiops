// Package examples 是平台自带的示例安装包：一个基础环境、一个产品，不下载任何东西，几秒装完。
// 用来先走一遍流程，也是写自己的安装包时照着改的样子。
package examples

import (
	"bytes"
	"embed"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"hiops/internal/pack"
)

//go:embed all:demo-store all:demo-app
var files embed.FS

// Names 是全部示例包，被依赖的在前。
var Names = []string{"demo-store", "demo-app"}

// Archive 把一个示例包打成 tar.gz。
func Archive(name string) (*bytes.Buffer, error) {
	if !slices.Contains(Names, name) {
		return nil, fs.ErrNotExist
	}
	sub, err := fs.Sub(files, name)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "hiops-example-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := os.CopyFS(filepath.Join(dir, name), sub); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	_, err = pack.Write(filepath.Join(dir, name), &out)
	return &out, err
}
