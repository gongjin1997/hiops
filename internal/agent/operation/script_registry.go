package operation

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

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const (
	SignedScriptRegistryFilename = "script-registry.signed.json"
	ScriptSigningKeyFilename     = "script-signing.key.json"
)

type PersistedScriptSigningKey struct {
	NodeID     string `json:"nodeId"`
	KeyVersion int    `json:"keyVersion"`
	KeyHex     string `json:"keyHex"`
}

func (a *Runner) signedScriptCachePath() string {
	if strings.TrimSpace(a.Opts.Root) == "" {
		return ""
	}
	return filepath.Join(a.Opts.Root, SignedScriptRegistryFilename)
}

func (a *Runner) scriptSigningKeyPath() string {
	if strings.TrimSpace(a.Opts.Root) == "" {
		return ""
	}
	return filepath.Join(a.Opts.Root, ScriptSigningKeyFilename)
}

func (a *Runner) HasSignedScriptCache() bool {
	p := a.signedScriptCachePath()
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func (a *Runner) loadScriptSigningKey() ([]byte, int, error) {
	keyPath := a.scriptSigningKeyPath()
	if keyPath == "" {
		return nil, 0, basicFileError("节点未配置脚本登记密钥目录")
	}
	if _, err := os.Stat(keyPath); errors.Is(err, os.ErrNotExist) {
		return nil, 0, os.ErrNotExist
	}
	raw, err := readLocalOperationFile(keyPath, 64<<10, false)
	if err != nil {
		return nil, 0, basicFileError("无法读取节点脚本签名密钥文件")
	}
	var stored PersistedScriptSigningKey
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&stored); err != nil || dec.Decode(new(any)) != io.EOF {
		return nil, 0, basicFileError("节点脚本签名密钥文件格式无效")
	}
	if strings.TrimSpace(a.Opts.NodeID) != "" && stored.NodeID != a.Opts.NodeID {
		return nil, 0, basicFileError("节点脚本签名密钥与当前节点编号不符")
	}
	if stored.KeyVersion < 1 {
		return nil, 0, basicFileError("节点脚本签名密钥版本无效")
	}
	keyBytes, err := hex.DecodeString(strings.TrimSpace(stored.KeyHex))
	if err != nil || len(keyBytes) != agentproto.ScriptSigningKeyBytes {
		return nil, 0, basicFileError("节点脚本签名密钥内容无效")
	}
	return keyBytes, stored.KeyVersion, nil
}

func (a *Runner) saveScriptSigningKey(keyBytes []byte, version int) error {
	keyPath := a.scriptSigningKeyPath()
	if keyPath == "" {
		return basicFileError("节点未配置脚本登记密钥目录")
	}
	if len(keyBytes) != agentproto.ScriptSigningKeyBytes || version < 1 {
		return basicFileError("节点脚本签名密钥无效")
	}
	encoded, err := json.Marshal(PersistedScriptSigningKey{
		NodeID:     a.Opts.NodeID,
		KeyVersion: version,
		KeyHex:     hex.EncodeToString(keyBytes),
	})
	if err != nil {
		return err
	}
	return writeSignedScriptCacheAtomic(keyPath, encoded)
}

func (a *Runner) claimScriptSigningKey(ctx context.Context, currentKey []byte, currentVersion int) ([]byte, int, error) {
	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	resp, err := a.RequestHeaders(callCtx, http.MethodPost, agentproto.ScriptRegistryKeyPath, "", nil, http.Header{
		agentproto.ScriptRegistryHeader: {agentproto.ScriptRegistryVersion},
	})
	if err != nil {
		return nil, 0, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if readErr != nil {
		return nil, 0, readErr
	}
	var prov agentproto.ScriptSigningKeyProvision
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&prov); err != nil || dec.Decode(new(any)) != io.EOF {
		return nil, 0, basicFileError("平台下发的节点脚本签名密钥格式无效")
	}
	newKey, err := agentproto.VerifyScriptKeyProvision(&prov, a.Opts.NodeID, currentKey, currentVersion)
	if err != nil {
		return nil, 0, basicFileError(err.Error())
	}
	if err := a.saveScriptSigningKey(newKey, prov.KeyVersion); err != nil {
		return nil, 0, err
	}
	return newKey, prov.KeyVersion, nil
}

// syncScriptRegistry fetches the platform-signed approved script registry (and revoked digests),
// provisions or rotates the node's independent random signing key over the authenticated channel
// when needed, verifies the v2 HMAC-SHA256 signature and every content digest before writing
// the local cache atomically, and acknowledges synced digests back to the platform.
func (a *Runner) SyncScriptRegistry(ctx context.Context) error {
	cachePath := a.signedScriptCachePath()
	if cachePath == "" || strings.TrimSpace(a.Opts.Token) == "" {
		return nil
	}
	key, keyVer, keyErr := a.loadScriptSigningKey()
	if keyErr != nil && !errors.Is(keyErr, os.ErrNotExist) {
		return keyErr
	}
	if errors.Is(keyErr, os.ErrNotExist) {
		var err error
		key, keyVer, err = a.claimScriptSigningKey(ctx, nil, 0)
		if err != nil {
			var statusErr *transport.ResponseError
			if errors.As(err, &statusErr) && (statusErr.Code == http.StatusNotFound || statusErr.Code == http.StatusMethodNotAllowed) {
				return nil
			}
			return err
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	header := http.Header{agentproto.ScriptRegistryHeader: {agentproto.ScriptRegistryVersion}}
	if tag, _ := a.registryTag.Load().(string); tag != "" && a.HasSignedScriptCache() {
		header.Set("If-None-Match", tag)
	}
	resp, err := a.RequestHeaders(callCtx, http.MethodGet, agentproto.ScriptRegistryPath, "", nil, header)
	if err != nil {
		var statusErr *transport.ResponseError
		if errors.As(err, &statusErr) && (statusErr.Code == http.StatusNotFound || statusErr.Code == http.StatusMethodNotAllowed || statusErr.Code == http.StatusNotModified) {
			// 304: the cached, verified and acknowledged registry is current.
			return nil
		}
		return err
	}
	keyPending := strings.TrimSpace(resp.Header.Get(agentproto.ScriptKeyPendingHeader)) == "1"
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

	if keyPending || bundle.KeyVersion > keyVer {
		newKey, newVer, cerr := a.claimScriptSigningKey(ctx, key, keyVer)
		if cerr != nil {
			// If the bundle itself requires a newer key version, fail immediately.
			if bundle.KeyVersion > keyVer {
				return cerr
			}
		} else {
			key, keyVer = newKey, newVer
		}
	}

	if err := agentproto.VerifyScriptRegistry(&bundle, a.Opts.NodeID, key, keyVer); err != nil {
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
		Revision:   bundle.Revision,
		KeyVersion: bundle.KeyVersion,
		Digests:    digests,
	})
	if err != nil {
		return nil
	}
	ackCtx, ackCancel := context.WithTimeout(ctx, 8*time.Second)
	defer ackCancel()
	ackResp, ackErr := a.Request(ackCtx, http.MethodPost, agentproto.ScriptRegistryAckPath, "", bytes.NewReader(ackBody))
	if ackErr == nil {
		ackResp.Body.Close()
		// Ask for changes only once the platform has this node's receipt;
		// until then every sync fetches and acknowledges in full.
		a.registryTag.Store(agentproto.ScriptRegistryETag(&bundle))
	} else {
		a.registryTag.Store("")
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

// loadSignedScriptRegistry reads and strictly verifies the local signed cache
// using the node's persisted random signing key and monotonic minimum key version.
func (a *Runner) loadSignedScriptRegistry() (*agentproto.SignedScriptRegistry, error) {
	cachePath := a.signedScriptCachePath()
	if cachePath == "" {
		return nil, basicFileError("节点未配置脚本登记缓存目录")
	}
	key, keyVer, err := a.loadScriptSigningKey()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, basicFileError("节点尚未获取脚本登记签名密钥")
		}
		return nil, err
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
	if err := agentproto.VerifyScriptRegistry(&reg, a.Opts.NodeID, key, keyVer); err != nil {
		return nil, basicFileError(err.Error())
	}
	return &reg, nil
}

func findSignedScriptInBundle(reg *agentproto.SignedScriptRegistry, app, env, execUser, scriptType, digest string) (*agentproto.SignedScriptEntry, []byte, error) {
	wantType := agentproto.CanonicalScriptType(scriptType)
	// The platform keeps one row per account, type and content, so the same
	// content can be registered for several accounts, or for one account and
	// for any account. A row for exactly the requested account wins.
	var matched *agentproto.SignedScriptEntry
	exact, tied := false, false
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
		rowExact := row.ExecuteUser == execUser
		switch {
		case matched == nil || rowExact && !exact:
			matched, exact, tied = row, rowExact, false
		case rowExact == exact:
			tied = true
		}
	}
	if tied {
		return nil, nil, basicFileError("同一脚本内容登记了多个执行账号，请在作业中选择执行账号")
	}
	if matched == nil {
		return nil, nil, nil
	}
	src := []byte(matched.Content)
	sum := sha256.Sum256(src)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, nil, basicFileError("节点脚本内容与已登记摘要不符")
	}
	return matched, src, nil
}

// resolveSignedScriptPolicy resolves a script execution request against the platform-signed
// registry FIRST, enforcing platform revocations and post-import legacy file disablement.
//
// Legacy local OperationsFile / IACOperationsFile compatibility (allowLegacy=true) is ONLY
// permitted when the script is NOT revoked by the platform AND the environment has NOT
// completed import-legacy. Compatibility fallback is scheduled for removal in P8-01.
func (a *Runner) resolveSignedScriptPolicy(ctx context.Context, app, env, execUser, scriptType, digest string, hasLegacyFile bool) (*agentproto.SignedScriptEntry, []byte, bool, error) {
	var reg *agentproto.SignedScriptRegistry
	if a.HasSignedScriptCache() {
		loaded, err := a.loadSignedScriptRegistry()
		if err != nil {
			// Cache exists on disk but failed signature/key-version/integrity verification — reject immediately!
			return nil, nil, false, err
		}
		reg = loaded
	}

	if reg != nil {
		if slices.Contains(reg.RevokedDigests, digest) {
			return nil, nil, false, basicFileError("该脚本已在平台撤销，节点拒绝执行")
		}
		entry, src, findErr := findSignedScriptInBundle(reg, app, env, execUser, scriptType, digest)
		if findErr != nil {
			return nil, nil, false, findErr
		}
		if entry != nil {
			return entry, src, false, nil
		}
	}

	// If server is configured, perform a live signed sync so newly approved scripts,
	// newly revoked scripts, key rotations, and import-legacy flags take immediate effect.
	if a.Base != "" && a.HTTP != nil && a.signedScriptCachePath() != "" {
		if syncErr := a.SyncScriptRegistry(ctx); syncErr != nil {
			if reg != nil && reg.LegacyImported {
				return nil, nil, false, basicFileError("节点已完成历史脚本导入，不再读取本地旧登记文件；请先在平台脚本仓库登记该脚本")
			}
			return nil, nil, false, syncErr
		}
		if a.HasSignedScriptCache() {
			loaded, err := a.loadSignedScriptRegistry()
			if err != nil {
				return nil, nil, false, err
			}
			reg = loaded
			if slices.Contains(reg.RevokedDigests, digest) {
				return nil, nil, false, basicFileError("该脚本已在平台撤销，节点拒绝执行")
			}
			entry, src, findErr := findSignedScriptInBundle(reg, app, env, execUser, scriptType, digest)
			if findErr != nil {
				return nil, nil, false, findErr
			}
			if entry != nil {
				return entry, src, false, nil
			}
		}
	}

	if reg != nil && reg.LegacyImported {
		return nil, nil, false, basicFileError("节点已完成历史脚本导入，不再读取本地旧登记文件；请先在平台脚本仓库登记该脚本")
	}
	if hasLegacyFile {
		// 兼容旧节点本地登记文件（OperationsFile / IACOperationsFile），仅在平台未撤销且未完成
		// import-legacy 导入时允许回退；该兼容开关计划在 P8-01 删除。
		return nil, nil, true, nil
	}
	return nil, nil, false, basicFileError("节点未登记对应环境、执行账号与脚本摘要")
}
