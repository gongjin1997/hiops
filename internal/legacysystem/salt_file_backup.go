package legacysystem

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strings"
	"time"
)

const (
	saltFileBackupTimestamp = "20060102150405"
	linuxMaxPathBytes       = 4095 // PATH_MAX includes the trailing NUL.
	linuxMaxFilenameBytes   = 255
)

// ValidSaltFileBackup restricts a version to the same registered managed file
// followed by a calendar-valid yyyyMMddHHmmss suffix.
func ValidSaltFileBackup(source, versionPath string) bool {
	if !validSaltFilePath(source, saltFileRoot+"/") {
		return false
	}
	stamp, ok := strings.CutPrefix(versionPath, source+".")
	if !ok || len(stamp) != len(saltFileBackupTimestamp) {
		return false
	}
	// The derived leaf can exceed the registration limit by the suffix length.
	if len(versionPath) > linuxMaxPathBytes || len(path.Base(versionPath)) > linuxMaxFilenameBytes {
		return false
	}
	at, err := time.Parse(saltFileBackupTimestamp, stamp)
	return err == nil && at.Year() > 0 && at.Format(saltFileBackupTimestamp) == stamp
}

// RegisteredFileBackupDigest reads the registered destination's current
// digest. Its bytes can differ from the approved new file.
func (s *SaltBackend) RegisteredFileBackupDigest(ctx context.Context, target SaltTarget, source string) (string, error) {
	location, err := s.registeredFileLocation(ctx, target, source)
	if err != nil {
		return "", err
	}
	if location != saltFilePresent {
		return "", ErrSaltFileInvalid
	}
	return s.backupFileDigest(ctx, target, source)
}

func (s *SaltBackend) backupFileDigest(ctx context.Context, target SaltTarget, name string) (string, error) {
	stats, err := s.fileStats(ctx, target, name, false, true)
	if err != nil {
		return "", err
	}
	if !stats.matches(name, "file") || !saltFileDigest.MatchString(stats.Sum) {
		return "", ErrSaltFileInvalid
	}
	return stats.Sum, nil
}

func validSaltBackupTarget(target SaltTarget, source, versionPath, digest string) bool {
	return validSaltFileTarget(target) && ValidSaltFileBackup(source, versionPath) && saltFileDigest.MatchString(digest)
}

// VerifyRegisteredFileBackup checks the version against the digest recorded
// before dispatch. The live file may have changed since then.
func (s *SaltBackend) VerifyRegisteredFileBackup(ctx context.Context, target SaltTarget, source, versionPath, expectedSourceSHA256 string) (SaltFileResult, error) {
	if !validSaltBackupTarget(target, source, versionPath, expectedSourceSHA256) {
		return SaltFileFailed, ErrSaltFileInvalid
	}
	location, err := s.inspectValidatedSaltFileLocation(ctx, target, versionPath)
	if err != nil {
		return SaltFilePending, err
	}
	switch location {
	case saltFileMissingLeaf:
		return SaltFilePending, nil
	case saltFilePresent:
		digest, err := s.backupFileDigest(ctx, target, versionPath)
		if err != nil {
			return SaltFilePending, err
		}
		if digest != expectedSourceSHA256 {
			return SaltFileDigestMismatch, nil
		}
		return SaltFileSucceeded, nil
	default:
		return SaltFilePending, ErrSaltFileInvalid
	}
}

var (
	errSaltFileBackupPresent         = errors.New("Salt file backup version is already verified")
	errSaltFileBackupVersionMismatch = errors.New("existing Salt file backup version has a different SHA-256")
)

// BackupRegisteredFile makes the fixed two-argument file.copy call. The
// caller serializes mutations to this registered path, including installs.
// Salt can overwrite an existing file, so the target tree must be controlled
// by trusted writers during inspection and copy.
func (s *SaltBackend) BackupRegisteredFile(ctx context.Context, target SaltTarget, source, versionPath, expectedSourceSHA256 string, before func(context.Context) error) (SaltFileResult, error) {
	if !validSaltBackupTarget(target, source, versionPath, expectedSourceSHA256) {
		return SaltFileFailed, ErrSaltFileInvalid
	}
	prepare := func(ctx context.Context) error {
		state, err := s.VerifyRegisteredFileBackup(ctx, target, source, versionPath, expectedSourceSHA256)
		if err != nil {
			return err
		}
		switch state {
		case SaltFileSucceeded:
			if before != nil {
				if err := before(ctx); err != nil {
					return err
				}
			}
			return errSaltFileBackupPresent
		case SaltFileDigestMismatch:
			return errSaltFileBackupVersionMismatch
		}

		digest, err := s.RegisteredFileBackupDigest(ctx, target, source)
		if err != nil {
			return err
		}
		if digest != expectedSourceSHA256 {
			return ErrSaltFileSourceMismatch
		}
		state, err = s.VerifyRegisteredFileBackup(ctx, target, source, versionPath, expectedSourceSHA256)
		if err != nil {
			return err
		}
		if state == SaltFileDigestMismatch {
			return errSaltFileBackupVersionMismatch
		}
		if before != nil {
			if err := before(ctx); err != nil {
				return err
			}
		}
		if state == SaltFileSucceeded {
			return errSaltFileBackupPresent
		}
		return nil
	}
	call := saltFileLocal(target.Minion, "file.copy", []string{source, versionPath}, nil)
	var receipt saltFileEnvelope
	status, attempted, err := s.fileRequest(ctx, target.Master, call, &receipt, prepare)
	switch {
	case !attempted && errors.Is(err, errSaltFileBackupPresent):
		return SaltFileSucceeded, nil
	case !attempted && errors.Is(err, ErrSaltFileSourceMismatch):
		return SaltFileDigestMismatch, err
	case !attempted && errors.Is(err, errSaltFileBackupVersionMismatch):
		return SaltFileDigestMismatch, errors.Join(ErrSaltFileNotSent, err)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return SaltFileFailed, ErrSaltFileRejected
	case !attempted:
		return SaltFileFailed, errors.Join(ErrSaltFileNotSent, err)
	case err != nil || status != http.StatusOK || len(receipt.Return) != 1:
		return SaltFilePending, ErrSaltFileUnconfirmed
	}
	var hosts map[string]json.RawMessage
	if json.Unmarshal(receipt.Return[0], &hosts) != nil || len(hosts) != 1 {
		return SaltFilePending, ErrSaltFileUnconfirmed
	}
	switch string(hosts[target.Minion]) {
	case "false":
		return SaltFileFailed, nil
	case "true":
		return s.confirmSaltFileBackup(ctx, target, source, versionPath, expectedSourceSHA256)
	default:
		var message string
		if json.Unmarshal(hosts[target.Minion], &message) == nil &&
			(strings.EqualFold(strings.TrimSpace(message), "false") || HasSaltErrorKeyword(message)) {
			return SaltFileFailed, nil
		}
		return SaltFilePending, ErrSaltFileUnconfirmed
	}
}

func (s *SaltBackend) confirmSaltFileBackup(ctx context.Context, target SaltTarget, source, versionPath, expected string) (SaltFileResult, error) {
	version, err := s.VerifyRegisteredFileBackup(ctx, target, source, versionPath, expected)
	if err != nil || version == SaltFilePending {
		return SaltFilePending, errors.Join(ErrSaltFileUnconfirmed, err)
	}
	if version != SaltFileSucceeded {
		return SaltFileDigestMismatch, nil
	}
	current, err := s.RegisteredFileBackupDigest(ctx, target, source)
	if err != nil {
		return SaltFilePending, errors.Join(ErrSaltFileUnconfirmed, err)
	}
	if current != expected {
		// Takeover can still verify the recorded old bytes at the version path.
		return SaltFilePending, ErrSaltFileUnconfirmed
	}
	return SaltFileSucceeded, nil
}
