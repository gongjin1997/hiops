package software

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
)

const (
	SoftwareExecutable  = "executable"
	SoftwareElasticTar  = "elasticsearch-tar"
	maxSoftwareArchive  = 1 << 30
	maxSoftwareExpanded = 4 << 30
	maxSoftwareEntries  = 20000
)

var (
	ErrSoftwarePolicy = errors.New("本地软件包策略无效")
	errSoftwareInput  = errors.New("发布的软件包格式、摘要或本机架构无效")
	errSoftwareCache  = errors.New("节点软件缓存缺少已登记且可验证的离线包")
	ErrSoftwareTree   = errors.New("已安装软件内容核验失败")
)

type SoftwarePackagePolicy struct {
	Format   string `json:"format"`
	CacheDir string `json:"cacheDir,omitempty"`
}

type installedSoftware struct {
	Format  string                      `json:"format"`
	Package agentproto.SoftwareManifest `json:"package,omitempty"`
	Entries []softwareEntry             `json:"entries"`
}

type softwareEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func expectedSoftwarePackage(format string) *SoftwarePackagePolicy {
	if format == "" {
		return nil
	}
	return &SoftwarePackagePolicy{Format: format}
}

func (a *Manager) SoftwarePolicyFor(w *agentproto.ReleaseWork) (*SoftwarePackagePolicy, error) {
	if w.PackageFormat == "" {
		return nil, nil
	}
	policy, ok := a.Policies()[w.Application]
	if !ok || policy.Package == nil || policy.Package.Format != w.PackageFormat ||
		!serviceUnitPattern.MatchString(policy.Unit) || validateSoftwarePackagePolicy(policy.Package) != nil {
		return nil, ErrSoftwarePolicy
	}
	return policy.Package, nil
}

func validateSoftwarePackagePolicy(policy *SoftwarePackagePolicy) error {
	if policy == nil {
		return nil
	}
	switch policy.Format {
	case SoftwareExecutable:
		if policy.CacheDir == "" {
			return nil
		}
	case SoftwareElasticTar:
		if filepath.IsAbs(policy.CacheDir) && filepath.Clean(policy.CacheDir) == policy.CacheDir {
			return nil
		}
	}
	return ErrSoftwarePolicy
}

func SoftwareExecutablePaths(format string) []string {
	switch format {
	case SoftwareExecutable:
		return []string{"program"}
	case SoftwareElasticTar:
		return []string{"bin/elasticsearch", "jdk/bin/java"}
	}
	return nil
}

func decodeElasticPackage(path string) (agentproto.SoftwareManifest, error) {
	var result agentproto.SoftwareManifest
	raw, err := transport.ReadManagedFile(path, 4096)
	if err != nil {
		return result, errSoftwareInput
	}
	manifest, err := agentproto.ParseSoftwareManifest(raw)
	if err != nil {
		return result, errSoftwareInput
	}
	return manifest, nil
}

func StageSoftwarePackage(ctx context.Context, stage string, policy *SoftwarePackagePolicy) error {
	if policy == nil {
		return nil
	}
	installed := installedSoftware{Format: policy.Format}
	payload := filepath.Join(stage, "payload")
	tree := filepath.Join(stage, "software")
	if err := os.Mkdir(tree, 0755); err != nil {
		return ErrSoftwareTree
	}
	switch policy.Format {
	case SoftwareExecutable:
		if err := verifyLinuxELF(payload); err != nil {
			return err
		}
		program := filepath.Join(tree, "program")
		if err := copyExecutable(ctx, payload, program); err != nil {
			return err
		}
	case SoftwareElasticTar:
		manifest, err := decodeElasticPackage(payload)
		if err != nil {
			return err
		}
		if err := unpackElasticPackage(ctx, policy.CacheDir, tree, manifest); err != nil {
			return err
		}
		installed.Package = manifest
	default:
		return ErrSoftwarePolicy
	}
	entryPaths := SoftwareExecutablePaths(policy.Format)
	for _, name := range entryPaths {
		entry, err := fingerprintSoftwareFile(tree, name)
		if err != nil {
			return err
		}
		installed.Entries = append(installed.Entries, entry)
	}
	if policy.Format == SoftwareElasticTar {
		if err := verifyLinuxELF(filepath.Join(tree, "jdk/bin/java")); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(installed)
	if err != nil || transport.WriteFileSynced(filepath.Join(stage, "software.json"), raw) != nil {
		return ErrSoftwareTree
	}
	if err := transport.SyncDirectory(tree); err != nil {
		return ErrSoftwareTree
	}
	// Allow the registered service user to traverse this dedicated software
	// version directory. The original payload, configuration and receipt keep
	// the private modes assigned by the existing release installer.
	if err := os.Chmod(stage, 0755); err != nil {
		return ErrSoftwareTree
	}
	return nil
}

func elasticConfigurationPath(stage string) string {
	return filepath.Join(stage, "software", "config", "elasticsearch.yml")
}

func StageElasticConfiguration(ctx context.Context, stage, content string) error {
	if len(content) > transport.MaxConfig || strings.ContainsRune(content, 0) {
		return errSoftwareInput
	}
	file := elasticConfigurationPath(stage)
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil || resolved != file {
		return ErrSoftwareTree
	}
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || !trustedSoftwareFile(info) {
		return ErrSoftwareTree
	}
	// The staged tree is private to this install. Replace only the primary
	// Elasticsearch configuration and retain the vendor JVM and log settings.
	if err := os.Remove(file); err != nil {
		return ErrSoftwareTree
	}
	if err := writeSoftwareFile(ctx, file, strings.NewReader(content), 0640); err != nil {
		return err
	}
	return transport.SyncDirectory(filepath.Dir(file))
}

func verifyElasticConfiguration(stage string, size int64, digest string) error {
	file := elasticConfigurationPath(stage)
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil || resolved != file {
		return ErrSoftwareTree
	}
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || !trustedSoftwareFile(info) ||
		info.Mode().Perm()&0007 != 0 {
		return ErrSoftwareTree
	}
	return verifyFileDigest(file, size, digest)
}

func copyExecutable(ctx context.Context, source, destination string) error {
	input, err := transport.OpenManagedFile(source, transport.MaxArtifact)
	if err != nil {
		return errSoftwareInput
	}
	defer input.Close()
	return writeSoftwareFile(ctx, destination, input, 0555)
}

func verifyLinuxELF(name string) error {
	input, err := transport.OpenManagedFile(name, transport.MaxArtifact)
	if err != nil {
		return errSoftwareInput
	}
	defer input.Close()
	ese, err := elf.NewFile(input)
	if err != nil {
		return errSoftwareInput
	}
	var machine elf.Machine
	switch runtime.GOARCH {
	case "amd64":
		machine = elf.EM_X86_64
	case "arm64":
		machine = elf.EM_AARCH64
	default:
		return errSoftwareInput
	}
	if runtime.GOOS != "linux" || ese.Machine != machine || ese.Class != elf.ELFCLASS64 ||
		ese.Data != elf.ELFDATA2LSB || (ese.OSABI != elf.ELFOSABI_NONE && ese.OSABI != elf.ELFOSABI_LINUX) ||
		(ese.Type != elf.ET_EXEC && ese.Type != elf.ET_DYN) || ese.Entry == 0 ||
		!slices.ContainsFunc(ese.Progs, func(program *elf.Prog) bool { return program.Type == elf.PT_LOAD && program.Flags&elf.PF_X != 0 }) {
		return errSoftwareInput
	}
	return nil
}

func VerifySoftwarePackage(dir string, required *SoftwarePackagePolicy) error {
	raw, err := transport.ReadManagedFile(filepath.Join(dir, "software.json"), 4096)
	if errors.Is(err, os.ErrNotExist) && required == nil {
		// Preserve verification of versions installed before package support.
		return nil
	}
	if err != nil {
		return ErrSoftwareTree
	}
	var saved installedSoftware
	if json.Unmarshal(raw, &saved) != nil || required != nil && required.Format != saved.Format {
		return ErrSoftwareTree
	}
	expected := SoftwareExecutablePaths(saved.Format)
	if len(expected) == 0 || len(expected) != len(saved.Entries) {
		return ErrSoftwareTree
	}
	if saved.Format == SoftwareElasticTar {
		release, err := decodeElasticPackage(filepath.Join(dir, "payload"))
		if err != nil || release != saved.Package {
			return ErrSoftwareTree
		}
	}
	for i, name := range expected {
		entry, err := fingerprintSoftwareFile(filepath.Join(dir, "software"), name)
		if err != nil || entry != saved.Entries[i] {
			return ErrSoftwareTree
		}
	}
	return nil
}

func fingerprintSoftwareFile(root, key string) (softwareEntry, error) {
	var entry softwareEntry
	filePath := filepath.Join(root, filepath.FromSlash(key))
	resolved, err := filepath.EvalSymlinks(filePath)
	if err != nil || resolved != filePath {
		return entry, ErrSoftwareTree
	}
	file, err := transport.OpenManagedFile(filePath, maxSoftwareArchive)
	if err != nil {
		return entry, ErrSoftwareTree
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || stat.Size() == 0 || stat.Mode().Perm()&0111 == 0 || stat.Mode().Perm()&0022 != 0 {
		return entry, ErrSoftwareTree
	}
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(file, maxSoftwareArchive+1))
	if err != nil || n != stat.Size() {
		return entry, ErrSoftwareTree
	}
	return softwareEntry{key, hex.EncodeToString(digest.Sum(nil)), n}, nil
}

func openSoftwareCache(dir, digest string) (*os.File, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return nil, errSoftwareCache
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || !trustedSoftwareFile(info) {
		return nil, errSoftwareCache
	}
	file, err := transport.OpenManagedFile(filepath.Join(dir, digest+".tar.gz"), maxSoftwareArchive)
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, errSoftwareCache
	}
	info, err = file.Stat()
	if err != nil || !trustedSoftwareFile(info) || info.Size() == 0 {
		file.Close()
		return nil, errSoftwareCache
	}
	return file, nil
}

// The existing release hierarchy starts private to the node agent. Allow a
// locally registered service user to traverse fixed release paths without
// listing the directories or accessing private payload and receipt files.
func enableSoftwareTraversal(directory string) error {
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || !trustedSoftwareFile(info) {
		return ErrSoftwareTree
	}
	mode := info.Mode().Perm()
	if err := os.Chmod(directory, mode|0011); err != nil {
		return ErrSoftwareTree
	}
	return nil
}

func trustedSoftwareFile(info os.FileInfo) bool {
	metadata, ok := info.Sys().(*syscall.Stat_t)
	return ok && (metadata.Uid == 0 || metadata.Uid == uint32(os.Geteuid())) && info.Mode().Perm()&0022 == 0
}

type softwareReader struct {
	ctx    context.Context
	source io.Reader
}

func (r softwareReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(p)
}

func unpackElasticPackage(ctx context.Context, cache, output string, info agentproto.SoftwareManifest) error {
	file, err := openSoftwareCache(cache, info.SHA512)
	if err != nil {
		return errSoftwareCache
	}
	defer file.Close()
	digest := sha512.New()
	content := &io.LimitedReader{R: softwareReader{ctx, file}, N: maxSoftwareArchive + 1}
	source := bufio.NewReader(io.TeeReader(content, digest))
	if err := untarElasticPackage(ctx, output, info.Version, source); err != nil {
		return err
	}
	if content.N == 0 || hex.EncodeToString(digest.Sum(nil)) != info.SHA512 {
		return errSoftwareCache
	}
	return nil
}

func writeSoftwareFile(ctx context.Context, destination string, content io.Reader, mode os.FileMode) error {
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return ErrSoftwareTree
	}
	_, writeErr := io.Copy(file, softwareReader{ctx, content})
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return ErrSoftwareTree
	}
	return nil
}

func portableTarName(name string) bool {
	return len(name) <= 1024 && name != "." && name != ".." && !path.IsAbs(name) &&
		!strings.HasPrefix(name, "../") && !strings.ContainsAny(name, "\\\x00") && path.Clean(name) == name
}

type softwareArchiveLink struct{ location, target string }

func untarElasticPackage(ctx context.Context, output, version string, source *bufio.Reader) error {
	reader, err := gzip.NewReader(source)
	if err != nil {
		return errSoftwareInput
	}
	defer reader.Close()
	reader.Multistream(false)
	limited := &io.LimitedReader{R: reader, N: maxSoftwareExpanded + 1}
	tarReader := tar.NewReader(limited)
	prefix := "elasticsearch-" + version
	symlinks := []softwareArchiveLink{}
	seen := map[string]bool{}
	directories := map[string]bool{output: true}
	for {
		entry, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil || limited.N == 0 || len(seen) >= maxSoftwareEntries {
			return errSoftwareInput
		}
		name := entry.Name
		if entry.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if !portableTarName(name) || seen[name] || !safeTarPAX(entry.PAXRecords) {
			return errSoftwareInput
		}
		seen[name] = true
		if name == prefix && entry.Typeflag == tar.TypeDir {
			continue
		}
		relative, ok := strings.CutPrefix(name, prefix+"/")
		if !ok || !portableTarName(relative) {
			return errSoftwareInput
		}
		destination := filepath.Join(output, filepath.FromSlash(relative))
		for parent := filepath.Dir(destination); !directories[parent]; parent = filepath.Dir(parent) {
			directories[parent] = true
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
			return ErrSoftwareTree
		}
		switch entry.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(destination, 0755); err != nil {
				return ErrSoftwareTree
			}
			directories[destination] = true
		case tar.TypeReg:
			mode := os.FileMode(0444)
			if entry.Mode&0111 != 0 {
				mode = 0555
			}
			if err := writeSoftwareFile(ctx, destination, tarReader, mode); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if path.IsAbs(entry.Linkname) || strings.ContainsAny(entry.Linkname, "\\\x00") ||
				!portableTarName(path.Join(path.Dir(relative), entry.Linkname)) {
				return errSoftwareInput
			}
			symlinks = append(symlinks, softwareArchiveLink{destination, entry.Linkname})
		default:
			return errSoftwareInput
		}
	}
	// Consume to gzip EOF, including the checksum trailer. The archive length
	// cap includes padding and metadata, not just the bytes written to files.
	padding := zeroArchivePadding{}
	if _, err := io.Copy(padding, limited); err != nil || limited.N == 0 {
		return errSoftwareInput
	}
	if _, err := source.Peek(1); err != io.EOF {
		return errSoftwareInput
	}
	// Materialize validated links after unpacking every directory and file.
	// No tar entry can traverse a link created by an earlier entry.
	for _, link := range symlinks {
		if err := os.Symlink(link.target, link.location); err != nil {
			return ErrSoftwareTree
		}
	}
	for _, link := range symlinks {
		resolved, err := filepath.EvalSymlinks(link.location)
		if err != nil || !strings.HasPrefix(resolved, output+string(filepath.Separator)) {
			return errSoftwareInput
		}
	}
	for directory := range directories {
		if err := transport.SyncDirectory(directory); err != nil {
			return ErrSoftwareTree
		}
	}
	return nil
}

type zeroArchivePadding struct{}

func (zeroArchivePadding) Write(p []byte) (int, error) {
	for _, b := range p {
		if b != 0 {
			return 0, errSoftwareInput
		}
	}
	return len(p), nil
}

func safeTarPAX(fields map[string]string) bool {
	for key := range fields {
		if strings.HasPrefix(key, "GNU.sparse") || strings.HasPrefix(key, "SCHILY.") {
			return false
		}
	}
	return true
}
