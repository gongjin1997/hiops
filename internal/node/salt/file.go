package salt

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/recordformat"

	"net/http"
	"net/http/httptrace"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
)

var (
	ErrSaltFileInvalid           = errors.New("文件规则、节点归属或作业凭证无效")
	ErrSaltFileNotSent           = errors.New("文件作业尚未下发")
	ErrSaltFileSourceMismatch    = fmt.Errorf("已登记源文件的 SHA-256 不匹配: %w", ErrSaltFileNotSent)
	ErrSaltFileRejected          = errors.New("已登记 Salt 主控拒绝文件下发")
	ErrSaltFileUnconfirmed       = errors.New("文件作业可能已下发，受理未确认")
	ErrSaltFileLookupUnavailable = errors.New("已登记 Salt 文件作业结果暂不可确认")
	ErrSaltFileConflict          = errors.New("目标路径已存在不同内容的文件，未覆盖")
	ErrSaltFileLegacyMissing     = errors.New("旧目录受管文件不存在")
	ErrSaltFileLegacyCleanup     = errors.New("新目录文件已核验，但旧目录原文件未能确认清理")
)

// MigratedFileProof records the verified path, digest, and POSIX attributes
// of a managed file relocated into /opt/hiops/files/ during an upgrade.
type MigratedFileProof struct {
	SourcePath        string `json:"sourcePath"`
	DestinationPath   string `json:"destinationPath"`
	SHA256            string `json:"sha256"`
	Mode              string `json:"mode"`
	Owner             string `json:"owner"`
	Group             string `json:"group"`
	AlreadyMigrated   bool   `json:"alreadyMigrated,omitempty"`
	RemovedLegacyCopy bool   `json:"removedLegacyCopy"`
}

// SaltFileJob is a private receipt for a submission accepted by Salt. Store
// both fields server-side so the same authorized lookup works after restart.
type SaltFileJob struct {
	JID   string
	Proof string
}

type SaltFileResult string

const (
	SaltFilePending        SaltFileResult = "pending"
	SaltFileSucceeded      SaltFileResult = "succeeded"
	SaltFileFailed         SaltFileResult = "failed"
	SaltFileDigestMismatch SaltFileResult = "digest_mismatch"
)

const saltFileRoot = "/opt/hiops/files"

var (
	saltFileComponent = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	saltFileDigest    = regexp.MustCompile(`^[a-f0-9]{64}$`)
	saltFileJID       = regexp.MustCompile(`^[0-9]{20}$`)
)

func validSaltFilePath(value, prefix string) bool {
	relative, matched := strings.CutPrefix(value, prefix)
	if !matched || len(value) > 512 {
		return false
	}
	for component := range strings.SplitSeq(relative, "/") {
		if !saltFileComponent.MatchString(component) {
			return false
		}
	}
	return true
}

// ValidSaltFileRule checks the literal file paths and lower-case SHA-256 used
// by approved file rules. Authorization and approval belong to the caller.
func ValidSaltFileRule(source, destination, digest string) bool {
	return validSaltFilePath(source, "salt://file/") && validSaltFilePath(destination, saltFileRoot+"/") && saltFileDigest.MatchString(digest)
}

func (s *SaltBackend) fileJobProof(target SaltTarget, jid, destination, digest string) string {
	key, err := hex.DecodeString(s.key)
	if err != nil || len(key) != 32 {
		return ""
	}
	scope, _ := json.Marshal([]string{recordformat.V1().Receipt.File, s.environment, target.Grant, target.AssetID,
		target.Name, target.IP, target.Minion, strconv.FormatInt(target.Master.ID, 10), strconv.FormatInt(target.Master.Revision, 10),
		target.Master.endpoint, jid, destination, digest})
	proof := hmac.New(sha256.New, key)
	_, _ = proof.Write(scope)
	return hex.EncodeToString(proof.Sum(nil))
}

func validSaltFileTarget(target SaltTarget) bool {
	return target.AssetID != "" && target.Grant != "" && ValidMinionID(target.Minion) &&
		target.Master.ID > 0 && target.Master.Revision > 0 && usableSaltEndpoint(target.Master.endpoint)
}

type saltFileLowstate struct {
	Client     string         `json:"client"`
	Function   string         `json:"fun"`
	TargetType string         `json:"tgt_type,omitempty"`
	Target     []string       `json:"tgt,omitempty"`
	Args       []string       `json:"arg,omitempty"`
	Kwargs     map[string]any `json:"kwarg,omitempty"`
	JID        string         `json:"jid,omitempty"`
}

func saltFileLocal(minion, function string, args []string, kwargs map[string]any) saltFileLowstate {
	return saltFileLowstate{Client: "local", Function: function, TargetType: "list", Target: []string{minion}, Args: args, Kwargs: kwargs}
}

type saltFileEnvelope struct {
	Return []json.RawMessage `json:"return"`
}

// An explicit HTTP 401 is the only reason to replay a lowstate. A write
// attempted after acquiring a connection may have reached Salt even if the
// HTTP response is missing or cannot be parsed.
func (s *SaltBackend) fileRequest(ctx context.Context, master SaltMaster, call saltFileLowstate, out *saltFileEnvelope, before func(context.Context) error) (int, bool, error) {
	return s.fileRequestWithLimit(ctx, master, call, out, before, 64<<10)
}

func (s *SaltBackend) fileRequestWithLimit(ctx context.Context, master SaltMaster, call saltFileLowstate, out *saltFileEnvelope, before func(context.Context) error, limit int64) (int, bool, error) {
	token, err := s.token(ctx, master, nil)
	if err != nil {
		return 0, false, err
	}
	for attempt := range 2 {
		if before != nil {
			if err := before(ctx); err != nil {
				return 0, false, err
			}
		}
		var connected atomic.Bool
		request := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
		status, err := s.requestWithLimit(request, master, "/", token.value, []saltFileLowstate{call}, out, limit)
		if status != http.StatusUnauthorized || attempt == 1 {
			return status, connected.Load() || status != 0, err
		}
		token, err = s.token(ctx, master, token)
		if err != nil {
			return status, false, err
		}
	}
	return 0, false, ErrSaltUpstream
}

func (s *SaltBackend) fileReturns(ctx context.Context, target SaltTarget, call saltFileLowstate) (map[string]json.RawMessage, error) {
	return s.fileReturnsWithLimit(ctx, target, call, 64<<10)
}

func (s *SaltBackend) fileReturnsWithLimit(ctx context.Context, target SaltTarget, call saltFileLowstate, limit int64) (map[string]json.RawMessage, error) {
	var envelope saltFileEnvelope
	status, _, err := s.fileRequestWithLimit(ctx, target.Master, call, &envelope, nil, limit)
	if err != nil || status != http.StatusOK || len(envelope.Return) != 1 {
		return nil, ErrSaltFileLookupUnavailable
	}
	var results map[string]json.RawMessage
	if json.Unmarshal(envelope.Return[0], &results) != nil || results == nil || len(results) > 1 || len(results) == 1 && results[target.Minion] == nil {
		return nil, ErrSaltFileLookupUnavailable
	}
	return results, nil
}

func (s *SaltBackend) sourceDigest(ctx context.Context, target SaltTarget, source string) (string, error) {
	call := saltFileLocal(target.Minion, "cp.hash_file", []string{source}, map[string]any{"saltenv": "base"})
	result, err := s.fileReturns(ctx, target, call)
	if err != nil {
		return "", err
	}
	var hash struct {
		Type string `json:"hash_type"`
		Sum  string `json:"hsum"`
	}
	if json.Unmarshal(result[target.Minion], &hash) != nil || hash.Type != "sha256" || !saltFileDigest.MatchString(hash.Sum) {
		return "", ErrSaltFileNotSent
	}
	return hash.Sum, nil
}

type saltFileStats struct {
	Type   string `json:"type"`
	Target string `json:"target"`
	Mode   string `json:"mode"`
	Size   int64  `json:"size"`
	Sum    string `json:"sum"`
}

func (st saltFileStats) matches(pathname, kind string) bool {
	mode, err := strconv.ParseUint(st.Mode, 8, 16)
	return err == nil && mode&0o022 == 0 && st.Type == kind && st.Target == pathname
}

func (s *SaltBackend) fileStats(ctx context.Context, target SaltTarget, pathname string, follow, withHash bool) (saltFileStats, error) {
	var st saltFileStats
	options := map[string]any{"follow_symlinks": follow}
	if withHash {
		options["hash_type"] = "sha256"
	}
	result, err := s.fileReturns(ctx, target, saltFileLocal(target.Minion, "file.stats", []string{pathname}, options))
	if err != nil {
		return st, err
	}
	raw := result[target.Minion]
	var message string
	if json.Unmarshal(raw, &message) == nil && message == "ERROR: Path not found: "+pathname {
		return st, nil
	}
	if json.Unmarshal(raw, &st) != nil || st.Type == "" || st.Target == "" {
		return saltFileStats{}, ErrSaltFileLookupUnavailable
	}
	return st, nil
}

type saltFileLocation uint8

const (
	saltFileLocationUnknown saltFileLocation = iota
	saltFilePresent
	saltFileMissingLeaf
	saltFileMissingParent
)

// Salt's file.stats turns any lstat OSError into "Path not found". Verify
// absence with a successful listing of just the immediate, confirmed parent.
// This check never returns sibling names or Salt's raw error text.
func (s *SaltBackend) confirmMissingFileEntry(ctx context.Context, target SaltTarget, directory, component string) bool {
	result, err := s.fileReturns(ctx, target, saltFileLocal(target.Minion, "file.readdir", []string{directory}, nil))
	if err != nil {
		return false
	}
	var entries []string
	if json.Unmarshal(result[target.Minion], &entries) != nil || len(entries) < 2 || entries[0] != "." || entries[1] != ".." {
		return false
	}
	for _, name := range entries[2:] {
		if name == component || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			return false
		}
	}
	return true
}

// Check the canonical managed root, then lstat only components of this one
// approved destination. Stop at the first conclusively absent component.
func (s *SaltBackend) registeredFileLocation(ctx context.Context, target SaltTarget, destination string) (saltFileLocation, error) {
	if !validSaltFilePath(destination, saltFileRoot+"/") || !validSaltFileTarget(target) {
		return saltFileLocationUnknown, ErrSaltFileInvalid
	}
	return s.inspectValidatedSaltFileLocation(ctx, target, destination)
}

// inspectValidatedSaltFileLocation requires a validated target and a validated
// path strictly below saltFileRoot.
func (s *SaltBackend) inspectValidatedSaltFileLocation(ctx context.Context, target SaltTarget, destination string) (saltFileLocation, error) {
	parent := saltFileRoot
	root, err := s.fileStats(ctx, target, parent, true, false)
	if err != nil || !root.matches(parent, "dir") {
		return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
	}
	components := strings.Split(strings.TrimPrefix(destination, saltFileRoot+"/"), "/")
	for i, component := range components {
		pathname := parent + "/" + component
		leaf := i == len(components)-1
		st, err := s.fileStats(ctx, target, pathname, false, false)
		if err != nil {
			return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
		}
		if st.Type == "" {
			if !s.confirmMissingFileEntry(ctx, target, parent, component) {
				return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
			}
			if leaf {
				return saltFileMissingLeaf, nil
			}
			return saltFileMissingParent, nil
		}
		if leaf && st.matches(pathname, "file") {
			return saltFilePresent, nil
		}
		if leaf || !st.matches(pathname, "dir") {
			return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
		}
		parent = pathname
	}
	return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
}

// Existing-directory delivery uses the v92 file-server contract. The owner
// authorizes creating or replacing this exact leaf in a trusted canonical
// parent. This check does not attest to absence for presence or backup calls.
func (s *SaltBackend) acceptsFileInExistingParent(ctx context.Context, target SaltTarget, destination string, allowCreateLeaf bool) bool {
	parent := path.Dir(destination)
	dir, err := s.fileStats(ctx, target, parent, true, false)
	if err != nil || !dir.matches(parent, "dir") {
		return false
	}
	leaf, err := s.fileStats(ctx, target, destination, false, false)
	return err == nil && (leaf.matches(destination, "file") || allowCreateLeaf && leaf.Type == "")
}

func (s *SaltBackend) SubmitRegisteredFile(ctx context.Context, target SaltTarget, approvedSource, approvedDestination, digest string, makeDirs bool, beforeSubmit ...func(context.Context) error) (SaltFileJob, error) {
	var empty SaltFileJob
	if len(beforeSubmit) > 1 || !ValidSaltFileRule(approvedSource, approvedDestination, digest) ||
		!validSaltFileTarget(target) || s.fileJobProof(target, "", approvedDestination, digest) == "" {
		return empty, ErrSaltFileInvalid
	}
	prepare := func(ctx context.Context) error {
		if makeDirs {
			if _, err := s.registeredFileLocation(ctx, target, approvedDestination); err != nil {
				return ErrSaltFileNotSent
			}
		} else if !s.acceptsFileInExistingParent(ctx, target, approvedDestination, true) {
			return ErrSaltFileNotSent
		}
		actual, err := s.sourceDigest(ctx, target, approvedSource)
		if err != nil {
			return ErrSaltFileNotSent
		}
		if actual != digest {
			return ErrSaltFileSourceMismatch
		}
		if len(beforeSubmit) == 1 && beforeSubmit[0] != nil {
			if err := beforeSubmit[0](ctx); err != nil {
				return errors.Join(ErrSaltFileNotSent, err)
			}
		}
		return nil
	}
	call := saltFileLocal(target.Minion, "cp.get_file", []string{approvedSource, approvedDestination}, map[string]any{"saltenv": "base", "makedirs": makeDirs})
	call.Client = "local_async"
	var receipt saltFileEnvelope
	status, attempted, err := s.fileRequest(ctx, target.Master, call, &receipt, prepare)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return empty, ErrSaltFileRejected
	}
	if !attempted {
		if errors.Is(err, ErrSaltFileNotSent) {
			return empty, err
		}
		return empty, ErrSaltFileNotSent
	}
	if err != nil || status != http.StatusOK || len(receipt.Return) != 1 {
		return empty, ErrSaltFileUnconfirmed
	}
	var published map[string]json.RawMessage
	if json.Unmarshal(receipt.Return[0], &published) != nil || published == nil {
		return empty, ErrSaltFileUnconfirmed
	}
	// Salt's LocalClient.run_job returns an empty object when there is
	// no accepted publication, including when no minion matched.
	if len(published) == 0 {
		return empty, ErrSaltFileRejected
	}
	var jid string
	var minions []string
	if json.Unmarshal(published["jid"], &jid) != nil || !saltFileJID.MatchString(jid) ||
		json.Unmarshal(published["minions"], &minions) != nil || len(minions) != 1 || minions[0] != target.Minion {
		return empty, ErrSaltFileUnconfirmed
	}
	return SaltFileJob{JID: jid, Proof: s.fileJobProof(target, jid, approvedDestination, digest)}, nil
}

func (s *SaltBackend) LookupRegisteredFile(ctx context.Context, target SaltTarget, job SaltFileJob, approvedDestination, digest string) (SaltFileResult, error) {
	if !validSaltFilePath(approvedDestination, saltFileRoot+"/") || !saltFileDigest.MatchString(digest) ||
		!validSaltFileTarget(target) || !saltFileJID.MatchString(job.JID) || !saltFileDigest.MatchString(job.Proof) ||
		!hmac.Equal([]byte(job.Proof), []byte(s.fileJobProof(target, job.JID, approvedDestination, digest))) {
		return "", ErrSaltFileInvalid
	}
	call := saltFileLowstate{Client: "runner", Function: "jobs.lookup_jid", JID: job.JID}
	result, err := s.fileReturns(ctx, target, call)
	if err != nil {
		return "", err
	}
	if len(result) == 0 {
		return SaltFilePending, nil
	}
	raw := result[target.Minion]
	switch string(raw) {
	case `false`, `""`:
		return SaltFileFailed, nil
	}
	var returnedPath string
	if json.Unmarshal(raw, &returnedPath) != nil || returnedPath != approvedDestination {
		return "", ErrSaltFileLookupUnavailable
	}
	if !s.acceptsFileInExistingParent(ctx, target, approvedDestination, false) {
		return "", ErrSaltFileLookupUnavailable
	}
	st, err := s.fileStats(ctx, target, approvedDestination, false, true)
	if err != nil || !st.matches(approvedDestination, "file") || !saltFileDigest.MatchString(st.Sum) {
		return "", ErrSaltFileLookupUnavailable
	}
	if st.Sum != digest {
		return SaltFileDigestMismatch, nil
	}
	return SaltFileSucceeded, nil
}

type saltFullFileStats struct {
	saltFileStats
	User  string `json:"user"`
	Group string `json:"group"`
}

func validLegacyManagedRoot(root string) bool {
	cleaned := path.Clean(strings.TrimSpace(root))
	if cleaned == "" || cleaned != root || !strings.HasPrefix(cleaned, "/") || cleaned == "/" ||
		cleaned == saltFileRoot || strings.HasPrefix(cleaned, saltFileRoot+"/") || len(cleaned) > 256 {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(cleaned, "/"), "/")
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if !saltFileComponent.MatchString(p) {
			return false
		}
	}
	return true
}

func normalizeTrustedOctalMode(raw string) (string, bool) {
	v, err := strconv.ParseUint(strings.TrimSpace(raw), 8, 16)
	if err != nil || v&0o022 != 0 || v > 0o777 {
		return "", false
	}
	return fmt.Sprintf("%04o", v), true
}

func (s *SaltBackend) readVerifiedFileStats(ctx context.Context, target SaltTarget, pathname string) (saltFullFileStats, string, error) {
	if err := s.checkSaltFileLinks(ctx, target, pathname); err != nil {
		return saltFullFileStats{}, "", err
	}
	call := saltFileLocal(target.Minion, "file.stats", []string{pathname}, map[string]any{
		"follow_symlinks": false,
		"hash_type":       "sha256",
	})
	files, err := s.fileReturns(ctx, target, call)
	if err != nil {
		return saltFullFileStats{}, "", err
	}
	var st saltFullFileStats
	if err := json.Unmarshal(files[target.Minion], &st); err != nil || !st.matches(pathname, "file") || !saltFileDigest.MatchString(st.Sum) {
		return saltFullFileStats{}, "", ErrSaltFileLookupUnavailable
	}
	mode, ok := normalizeTrustedOctalMode(st.Mode)
	if !ok || !saltFileAccountName.MatchString(st.User) || !saltFileAccountName.MatchString(st.Group) {
		return saltFullFileStats{}, "", ErrSaltFileLookupUnavailable
	}
	return st, mode, nil
}

func (s *SaltBackend) inspectLocationUnderRoot(ctx context.Context, target SaltTarget, rootDir, fullPath string, allowMissingRoot bool) (saltFileLocation, error) {
	root, err := s.fileStats(ctx, target, rootDir, true, false)
	if err != nil {
		return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
	}
	if root.Type == "" {
		if allowMissingRoot {
			return saltFileMissingParent, nil
		}
		return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
	}
	if !root.matches(rootDir, "dir") {
		return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
	}
	parent := rootDir
	components := strings.Split(strings.TrimPrefix(fullPath, rootDir+"/"), "/")
	for i, component := range components {
		pathname := parent + "/" + component
		leaf := i == len(components)-1
		st, err := s.fileStats(ctx, target, pathname, false, false)
		if err != nil {
			return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
		}
		if st.Type == "" {
			if !s.confirmMissingFileEntry(ctx, target, parent, component) {
				return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
			}
			if leaf {
				return saltFileMissingLeaf, nil
			}
			return saltFileMissingParent, nil
		}
		if leaf && st.matches(pathname, "file") {
			return saltFilePresent, nil
		}
		if leaf || !st.matches(pathname, "dir") {
			return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
		}
		parent = pathname
	}
	return saltFileLocationUnknown, ErrSaltFileLookupUnavailable
}

func (s *SaltBackend) ensureManagedParentDirs(ctx context.Context, target SaltTarget, destination string) error {
	parentDir := path.Dir(destination)
	if parentDir == saltFileRoot {
		return nil
	}
	cur := saltFileRoot
	for component := range strings.SplitSeq(strings.TrimPrefix(parentDir, saltFileRoot+"/"), "/") {
		cur = cur + "/" + component
		st, err := s.fileStats(ctx, target, cur, false, false)
		if err != nil {
			return ErrSaltFileLookupUnavailable
		}
		if st.Type != "" {
			if !st.matches(cur, "dir") {
				return ErrSaltFileInvalid
			}
			continue
		}
		var receipt saltFileEnvelope
		call := saltFileLocal(target.Minion, "file.mkdir", []string{cur}, map[string]any{"mode": "0755"})
		status, _, err := s.fileRequest(ctx, target.Master, call, &receipt, nil)
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return ErrSaltFileRejected
		}
		if err != nil || status != http.StatusOK || explicitSaltFileAttributeFailure(status, receipt, target.Minion) {
			return ErrSaltFileUnconfirmed
		}
		after, err := s.fileStats(ctx, target, cur, false, false)
		if err != nil || !after.matches(cur, "dir") {
			return ErrSaltFileUnconfirmed
		}
	}
	return nil
}

func (s *SaltBackend) syncRelocatedAttributes(ctx context.Context, target SaltTarget, newPath string, wantUser, wantGroup, wantMode string, cur saltFullFileStats, curMode string) (saltFullFileStats, string, error) {
	if cur.User != wantUser || cur.Group != wantGroup {
		var receipt saltFileEnvelope
		call := saltFileLocal(target.Minion, "file.chown", []string{newPath, wantUser, wantGroup}, nil)
		status, _, err := s.fileRequest(ctx, target.Master, call, &receipt, nil)
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return saltFullFileStats{}, "", ErrSaltFileRejected
		}
		if err != nil || status != http.StatusOK || explicitSaltFileAttributeFailure(status, receipt, target.Minion) {
			return saltFullFileStats{}, "", ErrSaltFileUnconfirmed
		}
	}
	if curMode != wantMode {
		var receipt saltFileEnvelope
		call := saltFileLocal(target.Minion, "file.set_mode", []string{newPath, wantMode}, nil)
		status, _, err := s.fileRequest(ctx, target.Master, call, &receipt, nil)
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return saltFullFileStats{}, "", ErrSaltFileRejected
		}
		if err != nil || status != http.StatusOK || explicitSaltFileAttributeFailure(status, receipt, target.Minion) {
			return saltFullFileStats{}, "", ErrSaltFileUnconfirmed
		}
	}
	return s.readVerifiedFileStats(ctx, target, newPath)
}

// RelocateManagedFile moves one verified regular file from an approved previous
// root directory into /opt/hiops/files/ via Salt execution primitives only,
// preserving owner, group, octal mode and exact SHA-256 before removing the
// previous copy.
func (s *SaltBackend) RelocateManagedFile(ctx context.Context, target SaltTarget, legacyRoot, oldPath, newPath, expectedSHA256 string) (MigratedFileProof, error) {
	var empty MigratedFileProof
	if !validSaltFileTarget(target) || !validLegacyManagedRoot(legacyRoot) ||
		!validSaltFilePath(oldPath, legacyRoot+"/") || !validSaltFilePath(newPath, saltFileRoot+"/") ||
		(expectedSHA256 != "" && !saltFileDigest.MatchString(expectedSHA256)) {
		return empty, ErrSaltFileInvalid
	}

	dstLoc, err := s.inspectValidatedSaltFileLocation(ctx, target, newPath)
	if err != nil {
		return empty, err
	}
	srcLoc, err := s.inspectLocationUnderRoot(ctx, target, legacyRoot, oldPath, true)
	if err != nil {
		return empty, err
	}

	// Idempotent path: legacy file is already absent while destination is present.
	if srcLoc != saltFilePresent {
		if dstLoc == saltFilePresent {
			dst, dstMode, err := s.readVerifiedFileStats(ctx, target, newPath)
			if err != nil {
				return empty, err
			}
			if expectedSHA256 != "" && dst.Sum != expectedSHA256 {
				return empty, ErrSaltFileSourceMismatch
			}
			return MigratedFileProof{
				SourcePath:        oldPath,
				DestinationPath:   newPath,
				SHA256:            dst.Sum,
				Mode:              dstMode,
				Owner:             dst.User,
				Group:             dst.Group,
				AlreadyMigrated:   true,
				RemovedLegacyCopy: true,
			}, nil
		}
		return empty, ErrSaltFileLegacyMissing
	}

	src, srcMode, err := s.readVerifiedFileStats(ctx, target, oldPath)
	if err != nil {
		return empty, err
	}
	if expectedSHA256 != "" && src.Sum != expectedSHA256 {
		return empty, ErrSaltFileSourceMismatch
	}

	var dst saltFullFileStats
	var dstMode string
	if dstLoc == saltFilePresent {
		dst, dstMode, err = s.readVerifiedFileStats(ctx, target, newPath)
		if err != nil {
			return empty, err
		}
		if dst.Sum != src.Sum {
			return empty, ErrSaltFileConflict
		}
	} else {
		if dstLoc == saltFileMissingParent {
			if err := s.ensureManagedParentDirs(ctx, target, newPath); err != nil {
				return empty, err
			}
		}
		var receipt saltFileEnvelope
		call := saltFileLocal(target.Minion, "file.copy", []string{oldPath, newPath}, nil)
		status, _, err := s.fileRequest(ctx, target.Master, call, &receipt, nil)
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return empty, ErrSaltFileRejected
		}
		if err != nil || status != http.StatusOK || explicitSaltFileAttributeFailure(status, receipt, target.Minion) {
			return empty, ErrSaltFileUnconfirmed
		}
		dst, dstMode, err = s.readVerifiedFileStats(ctx, target, newPath)
		if err != nil {
			return empty, err
		}
		if dst.Sum != src.Sum {
			return empty, ErrSaltFileUnconfirmed
		}
	}

	if dst.User != src.User || dst.Group != src.Group || dstMode != srcMode {
		dst, dstMode, err = s.syncRelocatedAttributes(ctx, target, newPath, src.User, src.Group, srcMode, dst, dstMode)
		if err != nil {
			return empty, err
		}
	}
	if dst.Sum != src.Sum || dst.User != src.User || dst.Group != src.Group || dstMode != srcMode {
		return empty, ErrSaltFileUnconfirmed
	}

	proof := MigratedFileProof{
		SourcePath:      oldPath,
		DestinationPath: newPath,
		SHA256:          dst.Sum,
		Mode:            dstMode,
		Owner:           dst.User,
		Group:           dst.Group,
	}

	var rmReceipt saltFileEnvelope
	rmCall := saltFileLocal(target.Minion, "file.remove", []string{oldPath}, nil)
	rmStatus, _, rmErr := s.fileRequest(ctx, target.Master, rmCall, &rmReceipt, nil)
	if rmErr != nil || rmStatus != http.StatusOK || explicitSaltFileAttributeFailure(rmStatus, rmReceipt, target.Minion) {
		return proof, ErrSaltFileLegacyCleanup
	}
	afterOld, err := s.fileStats(ctx, target, oldPath, false, false)
	if err != nil || afterOld.Type != "" || !s.confirmMissingFileEntry(ctx, target, path.Dir(oldPath), path.Base(oldPath)) {
		return proof, ErrSaltFileLegacyCleanup
	}
	proof.RemovedLegacyCopy = true
	return proof, nil
}
