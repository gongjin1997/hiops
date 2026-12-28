package wire

import "time"

// Options carries the delivery settings a server starts with.
type Options struct {
	CredentialKey    string
	VersionSourceDir string
	PrecheckMaxAge   time.Duration
}
