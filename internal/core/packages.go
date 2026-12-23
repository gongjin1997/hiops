package core

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hiops/internal/pack"
	"hiops/internal/proto"
)

// Package 是安装包库里一个包的一个版本。
type Package struct {
	Name      string       `json:"name"`
	Version   string       `json:"version"`
	Digest    string       `json:"digest"`
	Spec      *pack.Spec   `json:"spec"`
	Files     []proto.File `json:"files"`
	Size      int64        `json:"size"`
	CreatedBy string       `json:"createdBy"`
	CreatedAt int64        `json:"createdAt"`
}

const packageColumns = "name, version, digest, spec, files, size, created_by, created_at"

func scanPackage(scan func(...any) error, p *Package) error {
	return scan(&p.Name, &p.Version, &p.Digest, jsonCol{&p.Spec}, jsonCol{&p.Files}, &p.Size, &p.CreatedBy, &p.CreatedAt)
}

// Packages 列出安装包库，同一个包的新版本在前。
func (c *Core) Packages() ([]Package, error) {
	all, err := list(c.db, scanPackage, "SELECT "+packageColumns+" FROM packages")
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.Spec.Kind != b.Spec.Kind {
			return a.Spec.Kind < b.Spec.Kind // base 在前
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return CompareVersions(a.Version, b.Version) > 0
	})
	return all, err
}

func getPackage(q querier, name, version string) (*Package, error) {
	var p Package
	err := scanPackage(q.QueryRow("SELECT "+packageColumns+" FROM packages WHERE name = ? AND version = ?", name, version).Scan, &p)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &Error{Status: http.StatusNotFound, Text: fmt.Sprintf("安装包库里没有 %s %s", name, version)}
	}
	return &p, err
}

// Package 取库里的一个安装包。
func (c *Core) Package(name, version string) (*Package, error) {
	return getPackage(c.db, name, version)
}

// CompareVersions 按段比较版本号，数字段按大小比：1.10 比 1.9 新，1.0-rc1 比 1.0 旧。
func CompareVersions(a, b string) int {
	split := func(s string) (main, pre []string) {
		s, rest, _ := strings.Cut(strings.TrimPrefix(s, "v"), "-")
		parts := func(s string) []string {
			return strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == '_' || r == '+' })
		}
		return parts(s), parts(rest)
	}
	compare := func(a, b []string) int {
		for i := range max(len(a), len(b)) {
			x, y := "0", "0"
			if i < len(a) {
				x = a[i]
			}
			if i < len(b) {
				y = b[i]
			}
			nx, ex := strconv.Atoi(x)
			ny, ey := strconv.Atoi(y)
			switch {
			case ex == nil && ey == nil && nx != ny:
				return nx - ny
			case (ex != nil || ey != nil) && x != y:
				return strings.Compare(x, y)
			}
		}
		return 0
	}
	am, ap := split(a)
	bm, bp := split(b)
	if r := compare(am, bm); r != 0 {
		return r
	}
	if (len(ap) == 0) != (len(bp) == 0) {
		return len(bp) - len(ap)
	}
	return compare(ap, bp)
}

func (c *Core) blob(sum string) string { return filepath.Join(c.Dir, "blobs", sum[:2], sum) }

// Blob 返回一个文件内容的路径，节点程序按编号来取。
func (c *Core) Blob(sum string) (string, bool) {
	if len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
		return "", false
	}
	return c.blob(sum), true
}

// ErrExists 表示库里已有同一版本、内容不同的包，要人确认才替换。
type ErrExists struct{ Title, Version string }

func (e *ErrExists) Error() string {
	return fmt.Sprintf("%s %s 已经有了，内容不一样", e.Title, e.Version)
}

// AddPackage 把一个安装包（压缩包或目录）收进库里。
func (c *Core) AddPackage(file, user string, replace bool) (*Package, error) {
	p := &Package{CreatedBy: user, CreatedAt: now()}
	spec, strip, err := pack.Read(file, func(e pack.Entry, r io.Reader) error {
		sum, err := c.store(r)
		if err != nil {
			return err
		}
		p.Files = append(p.Files, proto.File{Path: e.Path, Sum: sum, Size: e.Size, Exec: e.Exec})
		p.Size += e.Size
		return nil
	})
	defer c.sweep() // 没用上的内容顺手清掉
	if err != nil {
		return nil, packageError(err)
	}
	digest := sha256.New()
	slices.SortFunc(p.Files, func(a, b proto.File) int { return strings.Compare(a.Path, b.Path) })
	for i := range p.Files {
		f := &p.Files[i]
		var inside bool
		if f.Path, inside = strings.CutPrefix(f.Path, strip); !inside {
			return nil, Bad("压缩包里 %s 和 %s 不在同一个目录里", f.Path, pack.File)
		}
		fmt.Fprintf(digest, "%s\x00%s\x00%t\n", f.Path, f.Sum, f.Exec)
	}
	p.Name, p.Version, p.Spec, p.Digest = spec.Name, string(spec.Version), spec, hex.EncodeToString(digest.Sum(nil))
	old, err := getPackage(c.db, p.Name, p.Version)
	if err == nil {
		if old.Digest == p.Digest {
			return old, nil
		}
		if !replace {
			return nil, &ErrExists{spec.Title, p.Version}
		}
	}
	_, err = c.db.Exec("INSERT OR REPLACE INTO packages("+packageColumns+") VALUES(?,?,?,?,?,?,?,?)",
		p.Name, p.Version, p.Digest, toJSON(p.Spec), toJSON(p.Files), p.Size, p.CreatedBy, p.CreatedAt)
	return p, err
}

// Upload 收一个传上来的压缩包。
func (c *Core) Upload(r io.Reader, user string, replace bool) (*Package, error) {
	tmp, err := os.CreateTemp(filepath.Join(c.Dir, "tmp"), "upload-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, r)
	if err = errors.Join(err, tmp.Close()); err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			return nil, packageError(err)
		}
		return nil, Bad("上传中断了，请重试")
	}
	return c.AddPackage(tmp.Name(), user, replace)
}

// packageError 把读包时的错误变成给人看的话，磁盘满这类平台自己的问题也说清楚。
func packageError(err error) error {
	var problems pack.Problems
	var pathErr *fs.PathError
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return &Error{Status: http.StatusInsufficientStorage, Text: "平台服务器的磁盘满了，清理后再试"}
	case errors.As(err, &problems):
		return Bad("%s", problems)
	case errors.As(err, &pathErr):
		return err
	}
	return Bad("%s", err)
}

// store 按内容存一份，返回 SHA-256。内容相同只存一份。
func (c *Core) store(r io.Reader) (string, error) {
	tmp, err := os.CreateTemp(filepath.Join(c.Dir, "tmp"), "blob-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), r)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if at := time.Now(); os.Chtimes(c.blob(sum), at, at) == nil {
		return sum, nil // 已经有了，更新时间免得被 sweep 清掉
	}
	if err := os.MkdirAll(filepath.Dir(c.blob(sum)), 0o700); err != nil {
		return "", err
	}
	return sum, os.Rename(tmp.Name(), c.blob(sum))
}

// sweep 删掉没有任何安装包在用的内容。最近一小时的不动，可能正在上传别的包。
func (c *Core) sweep() {
	all, err := c.Packages()
	if err != nil {
		return
	}
	used := map[string]bool{}
	for _, p := range all {
		for _, f := range p.Files {
			used[f.Sum] = true
		}
	}
	filepath.WalkDir(filepath.Join(c.Dir, "blobs"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || used[d.Name()] {
			return nil
		}
		if info, err := d.Info(); err == nil && now()-info.ModTime().UnixMilli() > 60*60*1000 {
			os.Remove(path)
		}
		return nil
	})
}

// DeletePackage 从库里删掉一个版本。还有安装在用的不能删。
func (c *Core) DeletePackage(name, version string) (*Package, error) {
	p, err := getPackage(c.db, name, version)
	if err != nil {
		return nil, err
	}
	used, err := list(c.db, func(scan func(...any) error, s *string) error { return scan(s) }, `
		SELECT i.name FROM installs i JOIN runs r ON r.id = `+lastChange+`
		WHERE i.removed_at IS NULL AND i.package = ?1 AND (i.version = ?2 OR r.version = ?2) ORDER BY i.name`, name, version)
	if err != nil {
		return nil, err
	}
	if len(used) > 0 {
		return nil, Bad("%s 正在用这个版本，不能删", strings.Join(used, "、"))
	}
	if _, err := c.db.Exec("DELETE FROM packages WHERE name = ? AND version = ?", name, version); err != nil {
		return nil, err
	}
	c.sweep()
	return p, nil
}

// Incoming 是放在服务器 import 目录里、等着收进库的安装包。大文件用这个办法，不走浏览器。
type Incoming struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	At   int64  `json:"at"`
}

// ImportDir 是放大安装包的目录。
func (c *Core) ImportDir() string { return filepath.Join(c.Dir, "import") }

// Incomings 列出 import 目录里的安装包，新放的在前。
func (c *Core) Incomings() ([]Incoming, error) {
	entries, err := os.ReadDir(c.ImportDir())
	if err != nil {
		return nil, err
	}
	out := []Incoming{}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		in := Incoming{Name: e.Name(), Size: info.Size(), At: info.ModTime().UnixMilli()}
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(c.ImportDir(), e.Name(), pack.File)); err != nil {
				continue
			}
			in.Size = 0
		}
		out = append(out, in)
	}
	slices.SortFunc(out, func(a, b Incoming) int { return int(b.At - a.At) })
	return out, nil
}

// Import 收 import 目录里的一个安装包。
func (c *Core) Import(name, user string, replace bool) (*Package, error) {
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return nil, Bad("文件名不对")
	}
	file := filepath.Join(c.ImportDir(), name)
	if _, err := os.Stat(file); err != nil {
		return nil, Bad("%s 里没有 %s 了", c.ImportDir(), name)
	}
	return c.AddPackage(file, user, replace)
}
