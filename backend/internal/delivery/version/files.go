package version

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/artifact"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/environment/library"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
)

const maxDocumentBytes = 8 << 20
const artifactBufferSize = 256 << 10

// 与环境交付库共用相对路径规则。包内引用不能是外部地址。
func kitPath(key string) bool {
	return library.ValidKey(key) && !strings.ContainsRune(key, ':')
}

// 先检查文件类型和长度，读取时仍应用上限。整个过程受打开的目录约束。
func readKitText(root *os.Root, key string, limit int64) ([]byte, error) {
	name := filepath.FromSlash(key)
	info, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, httpx.Rejection(fmt.Sprintf("请检查 %s，需要 %d KiB 以内的常规文件", key, limit>>10))
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != info.Size() {
		return nil, httpx.Rejection(fmt.Sprintf("文件 %s 在读取中发生变化", key))
	}
	if !utf8.Valid(data) {
		return nil, httpx.Rejection(fmt.Sprintf("文件 %s 必须是 UTF-8 文本", key))
	}
	return data, nil
}

// The caller discards the returned file IDs on every unsuccessful import.
func (m *ManifestV2) stageFiles(ctx context.Context, root *os.Root, storage artifact.Store, owner artifact.Owner) ([]VersionFile, error) {
	// 同一相对路径只读取一次。每个服务声明的摘要仍要与实际文件逐一核对。
	type scriptFile struct{ content, digest string }
	scripts := make(map[string]scriptFile, len(m.Scripts))
	for i := range m.Scripts {
		sc := &m.Scripts[i]
		file, ok := scripts[sc.Path]
		if !ok {
			data, err := readKitText(root, sc.Path, ops.MaxScriptBytes)
			if err != nil {
				return nil, fmt.Errorf("读取版本脚本 %s 失败: %w", sc.Name, err)
			}
			file = scriptFile{string(data), store.SHA256Hex(data)}
			scripts[sc.Path] = file
		}
		if file.digest != sc.SHA256 {
			return nil, fmt.Errorf("脚本 %s SHA-256 校验失败（期望 %s，实际 %s）", sc.Name, sc.SHA256, file.digest)
		}
		sc.Content = file.content
	}
	var files []VersionFile
	for _, svc := range m.Services {
		for _, ref := range svc.files() {
			if ref.path == "" {
				continue
			}
			var file artifact.File
			var err error
			if ref.kind == "container_manifest" {
				file, err = m.stageManifest(ctx, root, storage, owner, svc.Name, ref.path)
			} else {
				file, err = stageSQL(ctx, root, storage, owner, ref.path)
			}
			if file.ID != "" {
				files = append(files, VersionFile{ID: store.UID(), ServiceName: svc.Name, Kind: ref.kind, RelPath: ref.path, FileID: file.ID})
			}
			if err != nil {
				return files, fmt.Errorf("服务 %s 的 %s 文件 %s 读取失败: %w", svc.Name, ref.kind, ref.path, err)
			}
		}
	}
	return files, nil
}

func (m *ManifestV2) stageManifest(ctx context.Context, root *os.Root, storage artifact.Store, owner artifact.Owner, service, rel string) (artifact.File, error) {
	data, err := readKitText(root, rel, maxDocumentBytes)
	if err != nil {
		return artifact.File{}, err
	}
	visible := serviceParameters(m.Parameters, service, "container")
	for key := range parameterKeys(data) {
		if _, ok := visible[key]; !ok {
			return artifact.File{}, httpx.Rejection(fmt.Sprintf("服务 %s 的容器清单 %s 引用了 %s，请在版本参数中为容器声明参数（parameters.json 或 manifest-v2.json）", service, rel, key))
		}
	}
	if _, err := ParseContainerManifest(string(data)); err != nil {
		return artifact.File{}, httpx.Rejection(fmt.Sprintf("服务 %s 的容器清单 %s 校验失败，请核对 YAML 格式、资源类型和 metadata.name", service, rel))
	}
	return storage.Stage(ctx, owner, bytes.NewReader(data))
}

// Validate a statement at a time and pin the exact bytes checked. Reading the
// same open descriptor twice avoids storing a second copy of the SQL file.
func stageSQL(ctx context.Context, root *os.Root, storage artifact.Store, owner artifact.Owner, rel string) (artifact.File, error) {
	src, size, err := (ArtifactEntry{ID: rel, Path: rel}).openSource(root)
	if err != nil {
		return artifact.File{}, err
	}
	defer src.Close()
	h := sha256.New()
	if err := sqlstep.ValidateScript(ctx, io.TeeReader(src, h)); err != nil {
		return artifact.File{}, httpx.Rejection(fmt.Sprintf("%s 无法执行，%s", rel, err))
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return artifact.File{}, err
	}
	file, err := storage.Stage(ctx, owner, src)
	if err == nil && !file.UTF8Text {
		return file, httpx.Rejection(fmt.Sprintf("SQL 文件 %s 需要不含空字节的 UTF-8 文本", rel))
	}
	if err == nil && (file.Size != size || file.SHA256 != hex.EncodeToString(h.Sum(nil))) {
		return file, httpx.Rejection(fmt.Sprintf("SQL 文件 %s 在读取中发生变化", rel))
	}
	return file, err
}

// Open the source under the configured root. Verify the handle, not only
// the path, before consuming bytes from a directory that may still change.
func (a ArtifactEntry) openSource(src *os.Root) (*os.File, int64, error) {
	key := filepath.FromSlash(a.Path)
	bad := httpx.Rejection(fmt.Sprintf("请检查制品 %s 是否存在且为常规文件", a.Path))
	if info, err := src.Stat(key); err != nil || !info.Mode().IsRegular() {
		return nil, 0, bad
	}
	f, err := src.Open(key)
	if err != nil {
		return nil, 0, bad
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, 0, bad
	}
	if info.Size() == 0 && strings.HasSuffix(a.Path, ".jar") {
		f.Close()
		return nil, 0, httpx.Rejection(fmt.Sprintf("制品 %s 是空文件，请提供可用的 JAR", a.Path))
	}
	return f, info.Size(), nil
}

func (a ArtifactEntry) inspect(ctx context.Context, src *os.Root, buf []byte) (int64, string, error) {
	f, size, err := a.openSource(src)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	n, sum, err := agentproto.CopyPayload(ctx, io.Discard, f, size, buf)
	if err == nil && n != size {
		return 0, "", httpx.Rejection(fmt.Sprintf("制品 %s 读取时大小发生变化", a.Path))
	}
	return n, sum, err
}

func (s *Service) stageArtifacts(ctx context.Context, root *os.Root, storage artifact.Store, owner artifact.Owner, m *ManifestV2, ids []string) error {
	templates := make(map[string][]*ServiceSpec)
	for i := range m.Services {
		svc := &m.Services[i]
		if svc.TemplateRef != "" {
			ref := "art-" + svc.TemplateRef
			templates[ref] = append(templates[ref], svc)
		}
	}
	for i := range m.Artifactory {
		if err := ctx.Err(); err != nil {
			return err
		}
		a := &m.Artifactory[i]
		if s.OnBeforeCopyArtifact != nil {
			if err := s.OnBeforeCopyArtifact(i, *a); err != nil {
				return err
			}
		}
		consumers := templates[a.ID]
		file, err := a.stage(ctx, root, storage, owner, m, consumers)
		ids[i] = file.ID
		if err != nil {
			return err
		}
		a.Size = file.Size
	}
	if err := m.validateCheckTargets(); err != nil {
		return err
	}
	return m.validateScriptRules()
}

// Only the parsed template is captured in memory. The parser sees exactly the
// bytes being signed off, even if a source is replaced while importing.
func (a ArtifactEntry) stage(ctx context.Context, root *os.Root, storage artifact.Store, owner artifact.Owner, m *ManifestV2, consumers []*ServiceSpec) (artifact.File, error) {
	f, size, err := a.openSource(root)
	if err != nil {
		return artifact.File{}, err
	}
	defer f.Close()
	var src io.Reader = f
	var raw bytes.Buffer
	if len(consumers) > 0 {
		if size > maxDocumentBytes {
			return artifact.File{}, httpx.Rejection(fmt.Sprintf("模板制品 %s 超过 8 MiB", a.ID))
		}
		src = io.TeeReader(io.LimitReader(f, size+1), &raw)
	}
	file, err := storage.Stage(ctx, owner, src)
	if err != nil {
		return file, err
	}
	if file.Size != size || file.SHA256 != a.ChecksumSHA256 {
		return file, httpx.Rejection(fmt.Sprintf("制品 %s 摘要与清单不一致，请核对交付源文件", a.Path))
	}
	if len(consumers) > 0 {
		if err := prepareBundle(ctx, raw.Bytes(), m, consumers); err != nil {
			return file, httpx.Rejection(fmt.Sprintf("模板制品 %s 无效，%s", a.ID, err))
		}
	}
	return file, nil
}
