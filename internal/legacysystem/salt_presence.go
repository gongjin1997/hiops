package legacysystem

import "context"

// RegisteredFileExists is the read-only observation of one authorized managed
// data file. An inaccessible path cannot be reported as a confirmed absence.
func (s *SaltBackend) RegisteredFileExists(ctx context.Context, target SaltTarget, destination string) (bool, error) {
	if !validSaltFileTarget(target) || !validSaltFilePath(destination, "/liveops/files/") {
		return false, ErrSaltFileInvalid
	}
	location, err := s.registeredFileLocation(ctx, target, destination)
	if err != nil {
		return false, err
	}
	switch location {
	case saltFilePresent:
		return true, nil
	case saltFileMissingLeaf, saltFileMissingParent:
		return false, nil
	default:
		return false, ErrSaltFileLookupUnavailable
	}
}
