package version

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"hiops/internal/delivery/library"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
)

const maxVersionFileBytes = 8 << 20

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
	for i := range m.Scripts {
		sc := &m.Scripts[i]
		data, err := readKitText(root, sc.Path, ops.MaxScriptBytes)
		if err != nil {
			return nil, fmt.Errorf("读取版本脚本 %s 失败: %w", sc.Name, err)
		}
		if got := store.SHA256Hex(data); got != sc.SHA256 {
			return nil, fmt.Errorf("脚本 %s SHA-256 校验失败（期望 %s，实际 %s）", sc.Name, sc.SHA256, got)
		}
		sc.Content = string(data)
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
			if ref.kind == "container_manifest" {
				if _, err := ParseContainerManifest(content); err != nil {
					return nil, httpx.Rejection(fmt.Sprintf("服务 %s 的容器清单 %s 校验失败，请核对 YAML 格式、资源类型和 metadata.name", svc.Name, ref.path))
				}
			}
			files = append(files, VersionFile{ID: store.UID(), ServiceName: svc.Name, Kind: ref.kind, RelPath: ref.path, SHA256: store.SHA256Hex(data), SizeBytes: len(data), Content: content})
		}
	}
	return files, nil
}
