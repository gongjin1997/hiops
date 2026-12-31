package version

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/environment/library"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
)

const maxVersionFileBytes = 8 << 20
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

func (m *ManifestV2) loadFiles(root *os.Root) ([]VersionFile, error) {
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
	for i := range m.Services {
		svc := &m.Services[i]
		for _, ref := range svc.files() {
			if ref.path == "" {
				continue
			}
			data, err := readKitText(root, ref.path, maxVersionFileBytes)
			if err != nil {
				return nil, fmt.Errorf("读取服务 %s 的 %s 文件 %s 失败: %w", svc.Name, ref.kind, ref.path, err)
			}
			content := string(data)
			if strings.TrimSpace(content) == "" {
				return nil, httpx.Rejection(fmt.Sprintf("服务 %s 的 %s 是空文件，请补充内容", svc.Name, ref.path))
			}
			if ref.kind == "container_manifest" {
				visible := serviceParameters(m.Parameters, svc.Name, "container")
				for key := range parameterKeys(data) {
					if _, ok := visible[key]; !ok {
						return nil, httpx.Rejection(fmt.Sprintf("服务 %s 的容器清单 %s 引用了 %s，请在版本参数中为容器声明参数（parameters.json 或 manifest-v2.json）", svc.Name, ref.path, key))
					}
				}
				if _, err := ParseContainerManifest(content); err != nil {
					return nil, httpx.Rejection(fmt.Sprintf("服务 %s 的容器清单 %s 校验失败，请核对 YAML 格式、资源类型和 metadata.name", svc.Name, ref.path))
				}
			} else if err := sqlstep.ValidateScript(content); err != nil {
				return nil, httpx.Rejection(fmt.Sprintf("服务 %s 的 %s 无法执行，%s", svc.Name, ref.path, err))
			}
			files = append(files, VersionFile{ID: store.UID(), ServiceName: svc.Name, Kind: ref.kind, RelPath: ref.path, SHA256: store.SHA256Hex(data), SizeBytes: len(data), Content: content})
		}
	}
	return files, nil
}

// 从同一文件流计算摘要。标准目录先生成清单，入库时一边搬运一边核对。
func (a ArtifactEntry) transfer(ctx context.Context, src *os.Root, dst io.Writer, buf []byte) (int64, string, error) {
	key := filepath.FromSlash(a.Path)
	info, err := src.Stat(key)
	if err != nil || !info.Mode().IsRegular() {
		return 0, "", httpx.Rejection(fmt.Sprintf("请检查制品 %s 是否存在且为常规文件", a.Path))
	}
	if info.Size() == 0 && strings.HasSuffix(a.Path, ".jar") {
		return 0, "", httpx.Rejection(fmt.Sprintf("制品 %s 是空文件，请提供可用的 JAR", a.Path))
	}
	if info.Size() > agentproto.MaxArtifactBytes {
		return 0, "", httpx.Rejection(fmt.Sprintf("制品 %s 大小超过单个制品的 10 GiB 上限", a.ID))
	}
	file, err := src.Open(key)
	if err != nil {
		return 0, "", fmt.Errorf("读取源制品 %s 失败: %w", a.Path, err)
	}
	defer file.Close()
	n, digest, err := agentproto.CopyPayload(ctx, dst, file, info.Size(), buf)
	if err != nil {
		return 0, "", err
	}
	if n != info.Size() {
		return 0, "", fmt.Errorf("制品 %s 搬运时大小发生变化", a.Path)
	}
	return n, digest, nil
}

// 暂存文件只有在整版校验完成时才能发布，失败后版本锁持有者回收暂存目录。
func (a *ArtifactEntry) copyVerified(ctx context.Context, src, stage *os.Root, name string, buf []byte) error {
	out, err := stage.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, digest, err := a.transfer(ctx, src, out, buf)
	closeErr := out.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if digest != a.ChecksumSHA256 {
		return httpx.Rejection(fmt.Sprintf("制品 %s 摘要与清单不一致，请核对交付源文件", a.Path))
	}
	a.Size = n
	return nil
}

// StageLocation 在节点领取事务中核对下发时确定的版本、制品、长度和摘要。
func StageLocation(ctx context.Context, tx *sql.Tx, ref agentproto.StageArtifactWork, size int64, digest string) (string, error) {
	var location string
	err := tx.QueryRowContext(ctx, `SELECT storage_location FROM delivery_version_artifacts
 WHERE version_id=$1 AND artifact_id=$2 AND size_bytes=$3 AND sha256=$4`, ref.VersionID, ref.ArtifactID, size, digest).Scan(&location)
	return location, err
}
