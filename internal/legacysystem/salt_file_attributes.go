package legacysystem

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

// SaltFileAttributes describes a registered file's owner, group and octal mode.
// An empty requested field preserves the corresponding observed attribute.
type SaltFileAttributes struct {
	Owner string
	Group string
	Mode  string
}

var saltFileAccountName = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_.-]{0,31}$")
var saltFileManagedMode = regexp.MustCompile("^0[46][04][04]$")

// ValidSaltFileAttributes recognizes portable account names and read/write
// modes with owner read access. Group and other users may have read only.
func ValidSaltFileAttributes(attributes SaltFileAttributes) bool {
	return (attributes.Owner == "" || saltFileAccountName.MatchString(attributes.Owner)) &&
		(attributes.Group == "" || saltFileAccountName.MatchString(attributes.Group)) &&
		(attributes.Mode == "" || saltFileManagedMode.MatchString(attributes.Mode))
}

// CheckRegisteredFileDeliveryTarget protects the same inode a Foundation
// job will subsequently manage. A hard-linked destination cannot be replaced.
func (s *SaltBackend) CheckRegisteredFileDeliveryTarget(ctx context.Context, target SaltTarget, destination string) error {
	location, err := s.registeredFileLocation(ctx, target, destination)
	if err != nil || location != saltFilePresent {
		return err
	}
	return s.checkSaltFileLinks(ctx, target, destination)
}

func (s *SaltBackend) checkSaltFileLinks(ctx context.Context, target SaltTarget, destination string) error {
	links, err := s.fileReturns(ctx, target, saltFileLocal(target.Minion, "file.is_hardlink", []string{destination}, nil))
	if err != nil {
		return err
	}
	switch string(links[target.Minion]) {
	case "true":
		return ErrSaltFileInvalid
	case "false":
		return nil
	default:
		return ErrSaltFileLookupUnavailable
	}
}

// InspectRegisteredFileAttributes returns attributes only when the registered
// ordinary file and its approved SHA-256 are independently verified.
func (s *SaltBackend) InspectRegisteredFileAttributes(ctx context.Context, target SaltTarget, destination, digest string) (SaltFileAttributes, error) {
	if !saltFileDigest.MatchString(digest) {
		return SaltFileAttributes{}, ErrSaltFileInvalid
	}
	location, err := s.registeredFileLocation(ctx, target, destination)
	if err != nil {
		return SaltFileAttributes{}, err
	}
	if location != saltFilePresent {
		return SaltFileAttributes{}, ErrSaltFileInvalid
	}

	// Salt resolves metadata operations by path. A hard link would let a
	// change to this destination alter the same inode through another path.
	if err := s.checkSaltFileLinks(ctx, target, destination); err != nil {
		return SaltFileAttributes{}, err
	}

	call := saltFileLocal(target.Minion, "file.stats", []string{destination}, map[string]any{
		"follow_symlinks": false,
		"hash_type":       "sha256",
	})
	files, err := s.fileReturns(ctx, target, call)
	if err != nil {
		return SaltFileAttributes{}, err
	}
	var file struct {
		saltFileStats
		User  string
		Group string
	}
	if err := json.Unmarshal(files[target.Minion], &file); err != nil || !file.matches(destination, "file") ||
		!saltFileDigest.MatchString(file.Sum) {
		return SaltFileAttributes{}, ErrSaltFileLookupUnavailable
	}
	if file.Sum != digest {
		return SaltFileAttributes{}, ErrSaltFileSourceMismatch
	}
	mode := file.Mode
	if len(mode) == 3 {
		mode = "0" + mode
	}
	if !saltFileAccountName.MatchString(file.User) || !saltFileAccountName.MatchString(file.Group) ||
		!saltFileManagedMode.MatchString(mode) {
		return SaltFileAttributes{}, ErrSaltFileLookupUnavailable
	}
	return SaltFileAttributes{Owner: file.User, Group: file.Group, Mode: mode}, nil
}

// ApplyRegisteredFileAttributes changes only a registered, previously delivered
// file. The caller serializes mutations of the destination and must provide a
// fresh authorization check for the current account, binding and worker claim.
// The managed tree must be controlled by trusted writers: Salt metadata calls
// and observations are separate requests.
func (s *SaltBackend) ApplyRegisteredFileAttributes(ctx context.Context, target SaltTarget, destination, digest string, attributes SaltFileAttributes, before func(context.Context) error) (SaltFileResult, error) {
	if !ValidSaltFileAttributes(attributes) || before == nil {
		return SaltFileFailed, ErrSaltFileInvalid
	}
	current, err := s.InspectRegisteredFileAttributes(ctx, target, destination, digest)
	if err != nil {
		return saltFileAttributesNotSent(err)
	}
	desired := current
	if attributes.Owner != "" {
		desired.Owner = attributes.Owner
	}
	if attributes.Group != "" {
		desired.Group = attributes.Group
	}
	if attributes.Mode != "" {
		desired.Mode = attributes.Mode
	}
	if desired == current {
		if err := before(ctx); err != nil {
			return saltFileAttributesNotSent(err)
		}
		return SaltFileSucceeded, nil
	}

	owned := SaltFileAttributes{Owner: desired.Owner, Group: desired.Group, Mode: current.Mode}
	if owned != current {
		call := saltFileLocal(target.Minion, "file.chown", []string{destination, owned.Owner, owned.Group}, nil)
		result, err := s.applySaltFileAttribute(ctx, target, destination, digest, current, owned, call, before)
		if result != SaltFileSucceeded || err != nil {
			return result, err
		}
	}
	if owned.Mode != desired.Mode {
		call := saltFileLocal(target.Minion, "file.set_mode", []string{destination, desired.Mode}, nil)
		return s.applySaltFileAttribute(ctx, target, destination, digest, owned, desired, call, before)
	}
	return SaltFileSucceeded, nil
}

func saltFileAttributesNotSent(err error) (SaltFileResult, error) {
	if errors.Is(err, ErrSaltFileSourceMismatch) {
		return SaltFileDigestMismatch, err
	}
	return SaltFileFailed, errors.Join(ErrSaltFileNotSent, err)
}

func (s *SaltBackend) applySaltFileAttribute(ctx context.Context, target SaltTarget, destination, digest string, previous, desired SaltFileAttributes, call saltFileLowstate, before func(context.Context) error) (SaltFileResult, error) {
	prepare := func(ctx context.Context) error {
		observed, err := s.InspectRegisteredFileAttributes(ctx, target, destination, digest)
		if err != nil {
			return err
		}
		if previous != observed {
			return ErrSaltFileLookupUnavailable
		}
		return before(ctx)
	}
	var receipt saltFileEnvelope
	status, attempted, err := s.fileRequest(ctx, target.Master, call, &receipt, prepare)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return SaltFileFailed, ErrSaltFileRejected
	}
	if !attempted {
		return saltFileAttributesNotSent(err)
	}

	// Even a valid Salt result does not prove the host file reached its desired
	// state. Ambiguous replies are reconciled by observation only.
	actual, observeErr := s.InspectRegisteredFileAttributes(ctx, target, destination, digest)
	if explicitSaltFileAttributeFailure(status, receipt, target.Minion) {
		return SaltFileFailed, nil
	}
	if observeErr == nil && actual == desired {
		return SaltFileSucceeded, nil
	}
	return SaltFilePending, errors.Join(ErrSaltFileUnconfirmed, err, observeErr)
}

func explicitSaltFileAttributeFailure(status int, receipt saltFileEnvelope, minion string) bool {
	if status != http.StatusOK || len(receipt.Return) != 1 {
		return false
	}
	var hosts map[string]json.RawMessage
	if json.Unmarshal(receipt.Return[0], &hosts) != nil || len(hosts) != 1 {
		return false
	}
	value := string(hosts[minion])
	if value == "false" {
		return true
	}
	var message string
	return json.Unmarshal(hosts[minion], &message) == nil &&
		(strings.EqualFold(strings.TrimSpace(message), "false") || HasSaltErrorKeyword(message))
}
