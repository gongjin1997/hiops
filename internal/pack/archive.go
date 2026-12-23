package pack

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const maxSpec = 1 << 20

// Entry 是安装包里的一个文件，Path 用 / 分隔，相对包的根。
type Entry struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Exec bool   `json:"exec"`
}

// ErrNotPackage 表示压缩包里没有 package.yaml。
var ErrNotPackage = errors.New("里面没有 " + File + "，它要放在压缩包的最外层，或者最外层唯一的目录里")

// Read 依次读出安装包的每个文件交给 each，读完返回说明。
// 压缩包里多包一层目录也认；each 收到的路径是压缩包里的原样路径，返回的 strip 是要去掉的那层目录。
func Read(file string, each func(Entry, io.Reader) error) (spec *Spec, strip string, err error) {
	specs := map[string][]byte{}
	visit := func(e Entry, r io.Reader) error {
		if path.Base(e.Path) == File && strings.Count(e.Path, "/") <= 1 {
			data, err := io.ReadAll(io.LimitReader(r, maxSpec+1))
			if err != nil {
				return err
			}
			if len(data) > maxSpec {
				return errors.New(File + " 太大了")
			}
			specs[path.Dir(e.Path)] = data
			r = bytes.NewReader(data)
		}
		return each(e, r)
	}
	info, err := os.Stat(file)
	if err != nil {
		return nil, "", err
	}
	if info.IsDir() {
		err = readDir(file, visit)
	} else {
		err = readArchive(file, visit)
	}
	if err != nil {
		return nil, "", err
	}
	data, ok := specs["."]
	if !ok {
		if len(specs) != 1 {
			return nil, "", ErrNotPackage
		}
		for dir := range specs {
			data, strip = specs[dir], dir+"/"
		}
	}
	spec, err = Parse(data)
	return spec, strip, err
}

func readDir(root string, visit func(Entry, io.Reader) error) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		info, err := os.Stat(p) // 链接到文件的，按那个文件收
		switch {
		case err != nil:
			return fmt.Errorf("%s 指向的文件不在", rel)
		case info.IsDir():
			return fmt.Errorf("%s 是指向目录的链接，换成真的目录，或者先打成 tar.gz 再放进来", rel)
		case !info.Mode().IsRegular():
			return fmt.Errorf("%s 不是普通文件，不能放进安装包", rel)
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		return visit(entry(rel, info.Size(), info.Mode()), f)
	})
}

func readArchive(file string, visit func(Entry, io.Reader) error) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	head, _ := r.Peek(262)
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		return readZip(file, visit)
	case bytes.HasPrefix(head, []byte("\x1f\x8b")):
		gz, err := gzip.NewReader(r)
		if err != nil {
			return broken(err)
		}
		return readTar(gz, visit)
	case len(head) == 262 && string(head[257:]) == "ustar":
		return readTar(r, visit)
	}
	return errors.New("只认 .tar.gz、.tar、.zip 格式的安装包")
}

func readTar(r io.Reader, visit func(Entry, io.Reader) error) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return broken(err)
		}
		switch h.Typeflag {
		case tar.TypeDir, tar.TypeXGlobalHeader:
			continue
		case tar.TypeReg:
		default:
			return notFile(h.Name)
		}
		name, err := clean(h.Name)
		if err != nil {
			return err
		}
		if err := visit(entry(name, h.Size, h.FileInfo().Mode()), tr); err != nil {
			return broken(err)
		}
	}
}

func readZip(file string, visit func(Entry, io.Reader) error) error {
	z, err := zip.OpenReader(file)
	if err != nil {
		return broken(err)
	}
	defer z.Close()
	for _, zf := range z.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		if !zf.Mode().IsRegular() {
			return notFile(zf.Name)
		}
		name, err := clean(zf.Name)
		if err != nil {
			return err
		}
		r, err := zf.Open()
		if err != nil {
			return broken(err)
		}
		err = visit(entry(name, int64(zf.UncompressedSize64), zf.Mode()), r)
		r.Close()
		if err != nil {
			return broken(err)
		}
	}
	return nil
}

func notFile(name string) error {
	return fmt.Errorf("%s 是链接，不是普通文件。用 hiops pkg build 打包会自动换成文件；自己打包就写 tar -czhf --hard-dereference", name)
}

// broken 把“读到一半没了”这类错误说成压缩包不完整，其他错误原样返回。
func broken(err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, gzip.ErrChecksum) || errors.Is(err, gzip.ErrHeader) ||
		errors.Is(err, tar.ErrHeader) || errors.Is(err, zip.ErrFormat) || errors.Is(err, zip.ErrChecksum) {
		return fmt.Errorf("压缩包不完整或损坏，请重新打包或重新上传（%w）", err)
	}
	return err
}

func clean(name string) (string, error) {
	p := path.Clean(strings.ReplaceAll(name, "\\", "/"))
	if p == "." || p == ".." || path.IsAbs(p) || strings.HasPrefix(p, "../") || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("压缩包里的路径 %q 跑到包外面去了", name)
	}
	return p, nil
}

// entry 记下文件；.sh 一律可执行，在 Windows 上打的包没有执行权限位也能用。
func entry(name string, size int64, mode fs.FileMode) Entry {
	return Entry{Path: name, Size: size, Exec: mode&0o111 != 0 || strings.HasSuffix(name, ".sh")}
}

// Load 只读说明，用于本地检查。
func Load(file string) (*Spec, error) {
	spec, _, err := Read(file, func(_ Entry, r io.Reader) error {
		_, err := io.Copy(io.Discard, r)
		return err
	})
	return spec, err
}

// Write 把目录打成 tar.gz，先检查 package.yaml。同样的内容每次打出来一模一样。
func Write(dir string, w io.Writer) (*Spec, error) {
	data, err := os.ReadFile(filepath.Join(dir, File))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%s 里没有 %s", dir, File)
		}
		return nil, err
	}
	spec, err := Parse(data)
	if err != nil {
		return nil, err
	}
	var files []Entry
	if err := readDir(dir, func(e Entry, _ io.Reader) error {
		files = append(files, e)
		return nil
	}); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return spec, WriteFiles(w, files, func(i int) string { return filepath.Join(dir, filepath.FromSlash(files[i].Path)) })
}

// WriteFiles 把一组文件打成 tar.gz，at 说出第几个文件的内容放在哪。
func WriteFiles(w io.Writer, files []Entry, at func(int) string) error {
	gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	tw := tar.NewWriter(gz)
	for i, e := range files {
		if err := addFile(tw, e, at(i)); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), gz.Close())
}

func addFile(tw *tar.Writer, e Entry, from string) error {
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	mode := int64(0o644)
	if e.Exec {
		mode = 0o755
	}
	if err := tw.WriteHeader(&tar.Header{Name: e.Path, Mode: mode, Size: e.Size, Format: tar.FormatPAX}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}
