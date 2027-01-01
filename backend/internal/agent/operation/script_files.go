package operation

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"hiops/internal/agentproto"
)

const ScriptCacheDirectory = "script-content"

func (a *Runner) scriptFile(digest string) string {
	return filepath.Join(a.Opts.Root, ScriptCacheDirectory, digest)
}

// The signed catalogue was verified before using any digest as a filename.
// Reuse a cached file only after actually checking its contents.
func (a *Runner) copyScript(ctx context.Context, entry *agentproto.SignedScriptEntry, dst io.Writer) error {
	src, err := openLocalOperationFile(a.scriptFile(entry.Digest))
	if err != nil {
		return err
	}
	defer src.Close()
	n, got, err := agentproto.CopyPayload(ctx, dst, src, entry.SizeBytes, make([]byte, 128<<10))
	if err != nil {
		return err
	}
	if n != entry.SizeBytes || got != entry.Digest {
		return basicFileError("节点脚本内容与已登记摘要不符")
	}
	return nil
}

// An interpreter sees only bytes from the verified, unlinked snapshot.
// Replacing or editing a cached file during execution cannot change them.
func (a *Runner) executionCopy(ctx context.Context, entry *agentproto.SignedScriptEntry) (*os.File, error) {
	f, err := os.CreateTemp(a.Opts.Root, ".script-exec-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err == nil {
		err = a.copyScript(ctx, entry, f)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (a *Runner) cacheScripts(ctx context.Context, reg *agentproto.SignedScriptRegistry) ([]string, error) {
	dir := a.scriptFile("")
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, basicFileError("脚本文件缓存目录需要是节点私有目录")
	}
	seen := make(map[string]int64)
	digests := make([]string, 0, len(reg.Scripts))
	for i := range reg.Scripts {
		entry := &reg.Scripts[i]
		hash := entry.Digest
		if n, ok := seen[hash]; ok {
			if n != entry.SizeBytes {
				return nil, basicFileError("已登记脚本的文件大小不一致")
			}
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err := a.copyScript(ctx, entry, io.Discard); err != nil {
			if err := writeCacheFile(a.scriptFile(hash), func(w io.Writer) error {
				return a.Download(ctx, agentproto.ScriptRegistryFilePrefix+hash, "", w, entry.SizeBytes, hash)
			}); err != nil {
				return nil, err
			}
		}
		seen[hash] = entry.SizeBytes
		digests = append(digests, hash)
	}
	return digests, nil
}

func (a *Runner) pruneScripts(keep []string) {
	live := make(map[string]bool, len(keep))
	for _, d := range keep {
		live[d] = true
	}
	files, _ := os.ReadDir(a.scriptFile(""))
	for _, f := range files {
		name := f.Name()
		if !live[name] && f.Type().IsRegular() && agentproto.ValidScriptDigest(name) {
			_ = os.Remove(a.scriptFile(name))
		}
	}
}
