// Package upgrade reads an offline release from the trusted local drop.
package upgrade

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const ManifestName = "release.json"
const ArchiveName = "hiops-linux-amd64.tar.gz"
const ArchiveBinaryPath = "hiops/bin/hiops"
const maxReleaseSize int64 = 256 << 20
const maxBinarySize int64 = 96 << 20

// VersionedArchiveName returns the canonical versioned release archive filename.
func VersionedArchiveName(version string) string {
	return "hiops-" + version + "-linux-amd64.tar.gz"
}

func openReleaseArchive(root *os.Root, version string) (*os.File, error) {
	if version != "" {
		f, err := root.Open(VersionedArchiveName(version))
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return root.Open(ArchiveName)
}

var versionSyntax = regexp.MustCompile(`^(0|[1-9][0-9]{0,2})(\.(0|[1-9][0-9]{0,2})){3}$`)
var digestSyntax = regexp.MustCompile(`^[a-f0-9]{64}$`)

type Release struct {
	Version       string `json:"version"`
	SchemaVersion int    `json:"schemaVersion"`
	BundleDigest  string `json:"sha256"`
	BinaryDigest  string `json:"binarySha256"`
}

type Source struct {
	Directory     string
	TrustedDigest string
}

func (s Source) Validate() error {
	if s.Directory == "" && s.TrustedDigest == "" {
		return nil
	}
	if s.Directory == "" || !digestSyntax.MatchString(s.TrustedDigest) {
		return errors.New("升级候选目录和经运维渠道确认的 SHA-256 必须同时设置")
	}
	return nil
}

func (s Source) Candidate() (Release, error) {
	var rel Release
	if err := s.Validate(); err != nil {
		return rel, err
	}
	if s.Directory == "" {
		return rel, os.ErrNotExist
	}
	root, err := os.OpenRoot(s.Directory)
	if err != nil {
		return rel, err
	}
	defer root.Close()
	m, err := root.Open(ManifestName)
	if err != nil {
		return rel, err
	}
	defer m.Close()
	raw, err := io.ReadAll(io.LimitReader(m, 8193))
	if err != nil {
		return rel, err
	}
	if len(raw) > 8192 || json.Unmarshal(raw, &rel) != nil || VersionValue(rel.Version) == 0 ||
		!digestSyntax.MatchString(rel.BinaryDigest) || rel.BundleDigest != s.TrustedDigest ||
		rel.SchemaVersion <= 0 || rel.SchemaVersion > 100000 {
		return rel, errors.New("本地升级发行信息无效或摘要未获信任")
	}
	f, err := openReleaseArchive(root, rel.Version)
	if err != nil {
		return rel, err
	}
	defer f.Close()
	if err = inspectArchive(f, rel, io.Discard); err != nil {
		return Release{}, err
	}
	return rel, nil
}

func VersionValue(v string) int64 {
	if !versionSyntax.MatchString(v) {
		return 0
	}
	var value int64
	for _, part := range strings.Split(v, ".") {
		n, _ := strconv.ParseInt(part, 10, 64)
		value = value*1000 + n
	}
	return value
}

// StageBinary extracts the single reviewed entry to a private temporary file.
// The caller can atomically install it after StageBinary returns successfully.
func (s Source) StageBinary(rel Release, dst *os.File) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if rel.BundleDigest != s.TrustedDigest {
		return errors.New("待安装制品的 SHA-256 已变更")
	}
	root, err := os.OpenRoot(s.Directory)
	if err != nil {
		return err
	}
	defer root.Close()
	archive, err := openReleaseArchive(root, rel.Version)
	if err != nil {
		return err
	}
	defer archive.Close()
	if err = inspectArchive(archive, rel, dst); err != nil {
		return err
	}
	return dst.Sync()
}

func inspectArchive(f *os.File, rel Release, dst io.Writer) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxReleaseSize {
		return errors.New("升级包必须为有效的本地普通文件")
	}
	compressed := &io.LimitedReader{R: f, N: maxReleaseSize + 1}
	bundleHash := sha256.New()
	input := io.TeeReader(compressed, bundleHash)
	reader, err := gzip.NewReader(input)
	if err != nil {
		return errors.New("升级包不是可读取的 gzip")
	}
	defer reader.Close()
	tarStream := &io.LimitedReader{R: reader, N: 512<<20 + 1}
	t := tar.NewReader(tarStream)
	found := false
	for {
		header, e := t.Next()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return errors.New("升级包目录无法读取")
		}
		if header.Name != ArchiveBinaryPath {
			continue
		}
		if found || header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > maxBinarySize {
			return errors.New("升级包中的 Go 入口文件无效")
		}
		found = true
		digest := sha256.New()
		n, e := io.Copy(io.MultiWriter(digest, dst), t)
		if e != nil || n != header.Size || hex.EncodeToString(digest.Sum(nil)) != rel.BinaryDigest {
			return errors.New("升级包入口文件与声明的 SHA-256 不一致")
		}
	}
	if _, err = io.Copy(io.Discard, tarStream); err != nil || tarStream.N <= 0 {
		return errors.New("升级包内容超过离线容量限制或已损坏")
	}
	if _, err = io.Copy(io.Discard, input); err != nil {
		return err
	}
	if !found || compressed.N <= 0 || hex.EncodeToString(bundleHash.Sum(nil)) != rel.BundleDigest {
		return fmt.Errorf("升级包与经信任的 SHA-256 不一致，或没有 Go 入口")
	}
	return nil
}
