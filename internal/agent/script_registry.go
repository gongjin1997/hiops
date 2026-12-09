package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"hiops/internal/agentproto"
)

const signedScriptRegistryFilename = "script-registry.signed.json"

func (a *agent) signedScriptCachePath() string {
	if strings.TrimSpace(a.opts.Root) == "" {
		return ""
	}
	return filepath.Join(a.opts.Root, signedScriptRegistryFilename)
}

func (a *agent) hasSignedScriptCache() bool {
	p := a.signedScriptCachePath()
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

// syncScriptRegistry fetches the platform-signed approved script registry,
// verifies its HMAC-SHA256 signature and every content digest before writing
// the local cache atomically, and acknowledges synced digests back to the platform.
func (a *agent) syncScriptRegistry(ctx context.Context) error {
	cachePath := a.signedScriptCachePath()
	if cachePath == "" || strings.TrimSpace(a.opts.Token) == "" {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	resp, err := a.requestHeaders(callCtx, http.MethodGet, agentproto.ScriptRegistryPath, "", nil, http.Header{
		agentproto.ScriptRegistryHeader: {agentproto.ScriptRegistryVersion},
	})
	if err != nil {
		var statusErr *responseError
		if errors.As(err, &statusErr) && (statusErr.code == http.StatusNotFound || statusErr.code == http.StatusMethodNotAllowed) {
			return nil
		}
		return err
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	if readErr != nil {
		return readErr
	}
	var bundle agentproto.SignedScriptRegistry
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&bundle); err != nil || dec.Decode(new(any)) != io.EOF {
		return basicFileError("平台下发的脚本登记包格式无效")
	}
	tokenHash := agentproto.TokenHashHex(a.opts.Token)
	if err := agentproto.VerifyScriptRegistry(&bundle, a.opts.NodeID, tokenHash); err != nil {
		return basicFileError(err.Error())
	}
	encoded, err := json.Marshal(bundle)
	if err != nil {
		return err
	}
	if err := writeSignedScriptCacheAtomic(cachePath, encoded); err != nil {
		return err
	}
	digests := make([]string, 0, len(bundle.Scripts))
	seen := map[string]bool{}
	for _, entry := range bundle.Scripts {
		if entry.Digest != "" && !seen[entry.Digest] {
			seen[entry.Digest] = true
			digests = append(digests, entry.Digest)
		}
	}
	slices.Sort(digests)
	ackBody, err := json.Marshal(agentproto.ScriptRegistryAck{
		Revision: bundle.Revision,
		Digests:  digests,
	})
	if err != nil {
		return nil
	}
	ackCtx, ackCancel := context.WithTimeout(ctx, 8*time.Second)
	defer ackCancel()
	ackResp, ackErr := a.request(ackCtx, http.MethodPost, agentproto.ScriptRegistryAckPath, "", bytes.NewReader(ackBody))
	if ackErr == nil {
		ackResp.Body.Close()
	}
	return nil
}

func writeSignedScriptCacheAtomic(target string, data []byte) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".script-registry-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// loadSignedScriptRegistry reads and strictly verifies the local signed cache.
// Any missing signature, tampered signature, tampered entry, or digest mismatch is rejected.
func (a *agent) loadSignedScriptRegistry() (*agentproto.SignedScriptRegistry, error) {
	cachePath := a.signedScriptCachePath()
	if cachePath == "" {
		return nil, basicFileError("节点未配置脚本登记缓存目录")
	}
	raw, err := readLocalOperationFile(cachePath, 4<<20, false)
	if err != nil {
		return nil, basicFileError("节点未同步已签名的脚本登记缓存")
	}
	var reg agentproto.SignedScriptRegistry
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&reg); err != nil || dec.Decode(new(any)) != io.EOF {
		return nil, basicFileError("节点签名脚本登记缓存格式无效")
	}
	tokenHash := agentproto.TokenHashHex(a.opts.Token)
	if err := agentproto.VerifyScriptRegistry(&reg, a.opts.NodeID, tokenHash); err != nil {
		return nil, basicFileError(err.Error())
	}
	return &reg, nil
}

// resolveSignedScriptEntry finds a verified approved script matching the work request.
// If the local signed cache is missing or does not yet include the requested digest,
// it performs one on-demand sync from the platform before rejecting.
func (a *agent) resolveSignedScriptEntry(ctx context.Context, app, env, execUser, scriptType, digest string) (*agentproto.SignedScriptEntry, []byte, error) {
	wantType := agentproto.CanonicalScriptType(scriptType)
	findIn := func(reg *agentproto.SignedScriptRegistry) (*agentproto.SignedScriptEntry, []byte, error) {
		var matched *agentproto.SignedScriptEntry
		for i := range reg.Scripts {
			row := &reg.Scripts[i]
			if row.Application != app {
				continue
			}
			if row.Environment != "" && row.Environment != env {
				continue
			}
			if row.ExecuteUser != "" && execUser != "" && row.ExecuteUser != execUser {
				continue
			}
			if agentproto.CanonicalScriptType(row.ScriptType) != wantType {
				continue
			}
			if row.Digest != digest {
				continue
			}
			if matched != nil {
				return nil, nil, basicFileError("节点签名登记缓存存在重复的脚本摘要")
			}
			matched = row
		}
		if matched == nil {
			return nil, nil, nil
		}
		src := []byte(matched.Content)
		sum := sha256.Sum256(src)
		if hex.EncodeToString(sum[:]) != digest {
			return nil, nil, basicFileError("节点脚本内容与已批准摘要不符")
		}
		return matched, src, nil
	}

	reg, err := a.loadSignedScriptRegistry()
	if err == nil {
		entry, src, findErr := findIn(reg)
		if findErr != nil {
			return nil, nil, findErr
		}
		if entry != nil {
			return entry, src, nil
		}
	} else if a.hasSignedScriptCache() {
		// Cache file exists on disk but failed signature/integrity verification — reject immediately!
		return nil, nil, err
	}

	// Cache missing or digest not yet present; attempt a live signed sync if server is configured.
	if a.base != "" && a.http != nil {
		if syncErr := a.syncScriptRegistry(ctx); syncErr != nil {
			if err != nil {
				return nil, nil, err
			}
			return nil, nil, syncErr
		}
		reg, err = a.loadSignedScriptRegistry()
		if err != nil {
			return nil, nil, err
		}
		entry, src, findErr := findIn(reg)
		if findErr != nil {
			return nil, nil, findErr
		}
		if entry != nil {
			return entry, src, nil
		}
	}
	return nil, nil, basicFileError("节点未登记对应环境、执行账号与已批准脚本摘要")
}
