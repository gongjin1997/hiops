package artifact

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"hiops/internal/delivery/wire"
	"hiops/internal/software"
)

const (
	errManualCachePathCreate = "本地缓存目录由平台按数据目录自动推导，不允许手工指定"
	errManualCachePathUpdate = "本地缓存目录由平台按数据目录自动推导，不允许手工指定或修改"
)

var safeCacheSegmentRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func safeCacheSegment(raw, prefix string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" && trimmed != "." && trimmed != ".." &&
		safeCacheSegmentRe.MatchString(trimmed) && !strings.Contains(trimmed, "..") {
		return trimmed
	}
	sum := sha256.Sum256([]byte(raw))
	return prefix + "-" + hex.EncodeToString(sum[:8])
}

func resolveObjectStoreCacheBaseRoot(opts wire.Options) (string, error) {
	if raw := strings.TrimSpace(opts.ObjectStoreCacheRoot); raw != "" {
		if strings.ContainsAny(raw, "\x00\r\n") || !filepath.IsAbs(raw) {
			return "", wire.RuleArgumentError("平台对象存储缓存根目录必须为绝对路径")
		}
		cleaned := filepath.Clean(raw)
		if cleaned == string(filepath.Separator) || filepath.Dir(cleaned) == cleaned {
			return "", wire.RuleArgumentError("平台对象存储缓存根目录不能为系统根目录")
		}
		return cleaned, nil
	}
	stageRoot := strings.TrimSpace(software.StagingDirectory())
	if stageRoot == "" || strings.ContainsAny(stageRoot, "\x00\r\n") || !filepath.IsAbs(stageRoot) {
		return "", wire.RuleArgumentError("平台数据暂存目录配置无效，无法推导对象存储缓存目录")
	}
	cleanedStage := filepath.Clean(stageRoot)
	if cleanedStage == string(filepath.Separator) || filepath.Dir(cleanedStage) == cleanedStage {
		return "", wire.RuleArgumentError("平台数据暂存目录不能为系统根目录")
	}
	return filepath.Join(cleanedStage, wire.ObjectStoreCacheSubdir), nil
}

// DeriveObjectStoreCachePath computes the deterministic, platform-owned local
// cache directory path for an object-store registration under the instance's
// configured data root, scoped by environment and store ID (D26). It never
// creates, moves, or deletes files on disk.
func DeriveObjectStoreCachePath(opts wire.Options, projectID, storeID string) (string, error) {
	id := strings.TrimSpace(storeID)
	if id == "" {
		return "", wire.RuleArgumentError("缺少对象存储编号")
	}
	baseRoot, err := resolveObjectStoreCacheBaseRoot(opts)
	if err != nil {
		return "", err
	}
	env := strings.TrimSpace(projectID)
	if env == "" {
		env = strings.TrimSpace(opts.ProjectID)
	}
	if env == "" {
		env = "main"
	}
	derived := filepath.Join(baseRoot, safeCacheSegment(env, "env"), safeCacheSegment(id, "store"))
	rel, err := filepath.Rel(baseRoot, derived)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", wire.RuleArgumentError("平台推导的缓存目录超出数据目录范围")
	}
	if utf8.RuneCountInString(derived) > 512 {
		return "", wire.RuleArgumentError("缓存目录过长")
	}
	return derived, nil
}

func parseRequestedCachePath(in wire.Object, op string) (string, error) {
	errMsg := errManualCachePathCreate
	if op == "update" {
		errMsg = errManualCachePathUpdate
	}
	// Reject any alias keys attempting to inject an arbitrary directory.
	for _, alias := range []string{"cache_path", "cacheDir", "cache_dir"} {
		v, ok := in[alias]
		if !ok || v == nil {
			continue
		}
		if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
			continue
		}
		return "", wire.RuleArgumentError(errMsg)
	}
	raw, exists := in["cachePath"]
	if !exists || raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", wire.RuleArgumentError(errMsg)
	}
	return strings.TrimSpace(s), nil
}
