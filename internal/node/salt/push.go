package salt

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/recordformat"

	"net/http"
	"path"
	"strconv"
	"strings"
)

const (
	MaxSaltCollectBytes       = 4 << 20
	maxSaltCollectResponse    = 8 << 20
	MaxSaltRemoteCopyBytes    = 32 << 20
	maxSaltRemoteCopyResponse = 48 << 20
)

func ValidSaltCollectPath(pathname string) bool {
	if len(pathname) < 2 || len(pathname) > 512 || !strings.HasPrefix(pathname, "/") ||
		strings.ContainsAny(pathname, "\x00\r\n") || path.Clean(pathname) != pathname || pathname == "/" {
		return false
	}
	return true
}

func (s *SaltBackend) pushJobProof(target SaltTarget, jid, pathname string) string {
	key, err := hex.DecodeString(s.key)
	if err != nil || len(key) != 32 {
		return ""
	}
	scope, _ := json.Marshal([]string{recordformat.V1().Receipt.Push, s.environment, target.Grant, target.AssetID,
		target.Name, target.IP, target.Minion, strconv.FormatInt(target.Master.ID, 10), strconv.FormatInt(target.Master.Revision, 10),
		target.Master.endpoint, jid, pathname})
	proof := hmac.New(sha256.New, key)
	_, _ = proof.Write(scope)
	return hex.EncodeToString(proof.Sum(nil))
}

func (s *SaltBackend) statCollectableFile(ctx context.Context, target SaltTarget, pathname string) (saltFileStats, error) {
	return s.statCollectableFileWithLimit(ctx, target, pathname, MaxSaltCollectBytes)
}

func (s *SaltBackend) statCollectableFileWithLimit(ctx context.Context, target SaltTarget, pathname string, maxBytes int64) (saltFileStats, error) {
	// Stat without hashing first so Salt never opens a FIFO, device, or oversized file.
	meta, err := s.fileStats(ctx, target, pathname, false, false)
	if err != nil {
		return saltFileStats{}, err
	}
	if meta.Type == "" {
		return saltFileStats{}, ErrSaltFileNotSent
	}
	if meta.Type != "file" || meta.Target != pathname || meta.Size < 0 || meta.Size > maxBytes {
		return saltFileStats{}, ErrSaltFileInvalid
	}
	st, err := s.fileStats(ctx, target, pathname, false, true)
	if err != nil {
		return saltFileStats{}, err
	}
	if st.Type != "file" || st.Target != pathname || st.Size != meta.Size || !saltFileDigest.MatchString(st.Sum) {
		return saltFileStats{}, ErrSaltFileInvalid
	}
	return st, nil
}

// CollectRegisteredFile verifies an approved regular file on a Salt 3008.6
// Minion via file.stats (follow_symlinks=False, sha256) and retrieves its raw
// bytes via hashutil.base64_encodefile, failing closed if the SHA-256 or byte
// length differs.
func (s *SaltBackend) CollectRegisteredFile(ctx context.Context, target SaltTarget, pathname string, beforeRead ...func(context.Context) error) ([]byte, string, error) {
	return s.collectRegisteredFileWithLimit(ctx, target, pathname, MaxSaltCollectBytes, maxSaltCollectResponse, beforeRead...)
}

// CollectRegisteredFileForRemoteCopy collects a bounded file up to MaxSaltRemoteCopyBytes
// (32 MiB) under /opt/hiops/files/ for cross-master file.remote_copy with SHA-256 verification.
func (s *SaltBackend) CollectRegisteredFileForRemoteCopy(ctx context.Context, target SaltTarget, pathname string) ([]byte, string, error) {
	return s.collectRegisteredFileWithLimit(ctx, target, pathname, MaxSaltRemoteCopyBytes, maxSaltRemoteCopyResponse)
}

func (s *SaltBackend) collectRegisteredFileWithLimit(ctx context.Context, target SaltTarget, pathname string, maxBytes, maxResp int64, beforeRead ...func(context.Context) error) ([]byte, string, error) {
	if len(beforeRead) > 1 || !validSaltFileTarget(target) || !ValidSaltCollectPath(pathname) {
		return nil, "", ErrSaltFileInvalid
	}
	st, err := s.statCollectableFileWithLimit(ctx, target, pathname, maxBytes)
	if err != nil {
		return nil, "", err
	}
	if len(beforeRead) == 1 && beforeRead[0] != nil {
		if err := beforeRead[0](ctx); err != nil {
			return nil, "", errors.Join(ErrSaltFileNotSent, err)
		}
	}
	if st.Size == 0 {
		emptySum := sha256.Sum256(nil)
		if hex.EncodeToString(emptySum[:]) != st.Sum {
			return nil, "", ErrSaltFileSourceMismatch
		}
		return []byte{}, st.Sum, nil
	}
	call := saltFileLocal(target.Minion, "hashutil.base64_encodefile", []string{pathname}, nil)
	results, err := s.fileReturnsWithLimit(ctx, target, call, maxResp)
	if err != nil {
		return nil, "", err
	}
	raw, ok := results[target.Minion]
	if !ok {
		return nil, "", ErrSaltFileLookupUnavailable
	}
	var encoded string
	if json.Unmarshal(raw, &encoded) != nil {
		return nil, "", ErrSaltFileLookupUnavailable
	}
	clean := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, encoded)
	decoded, err := base64.StdEncoding.DecodeString(clean)
	if err != nil || int64(len(decoded)) != st.Size {
		return nil, "", ErrSaltFileSourceMismatch
	}
	sum := sha256.Sum256(decoded)
	actual := hex.EncodeToString(sum[:])
	if actual != st.Sum {
		return nil, "", ErrSaltFileSourceMismatch
	}
	return decoded, actual, nil
}

// SubmitRegisteredPush dispatches Salt's built-in cp.push (local_async) after
// verifying the target is a bounded regular file (not symlink/FIFO/dir).
func (s *SaltBackend) SubmitRegisteredPush(ctx context.Context, target SaltTarget, pathname string, beforeSubmit ...func(context.Context) error) (SaltFileJob, error) {
	var empty SaltFileJob
	if len(beforeSubmit) > 1 || !validSaltFileTarget(target) || !ValidSaltCollectPath(pathname) || s.pushJobProof(target, "", pathname) == "" {
		return empty, ErrSaltFileInvalid
	}
	prepare := func(ctx context.Context) error {
		if _, err := s.statCollectableFile(ctx, target, pathname); err != nil {
			return ErrSaltFileNotSent
		}
		if len(beforeSubmit) == 1 && beforeSubmit[0] != nil {
			if err := beforeSubmit[0](ctx); err != nil {
				return errors.Join(ErrSaltFileNotSent, err)
			}
		}
		return nil
	}
	call := saltFileLocal(target.Minion, "cp.push", []string{pathname}, nil)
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
	if len(published) == 0 {
		return empty, ErrSaltFileRejected
	}
	var jid string
	var minions []string
	if json.Unmarshal(published["jid"], &jid) != nil || !saltFileJID.MatchString(jid) ||
		json.Unmarshal(published["minions"], &minions) != nil || len(minions) != 1 || minions[0] != target.Minion {
		return empty, ErrSaltFileUnconfirmed
	}
	return SaltFileJob{JID: jid, Proof: s.pushJobProof(target, jid, pathname)}, nil
}

func (s *SaltBackend) LookupRegisteredPush(ctx context.Context, target SaltTarget, job SaltFileJob, pathname string) (SaltFileResult, error) {
	if !validSaltFileTarget(target) || !ValidSaltCollectPath(pathname) || !saltFileJID.MatchString(job.JID) || !saltFileDigest.MatchString(job.Proof) ||
		!hmac.Equal([]byte(job.Proof), []byte(s.pushJobProof(target, job.JID, pathname))) {
		return "", ErrSaltFileInvalid
	}
	call := saltFileLowstate{Client: "runner", Function: "jobs.lookup_jid", JID: job.JID}
	results, err := s.fileReturns(ctx, target, call)
	if err != nil {
		return "", err
	}
	if len(results) == 0 {
		return SaltFilePending, nil
	}
	switch string(results[target.Minion]) {
	case "true":
		return SaltFileSucceeded, nil
	case "false":
		return SaltFileFailed, nil
	default:
		return "", ErrSaltFileLookupUnavailable
	}
}
