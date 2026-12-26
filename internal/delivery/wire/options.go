package wire

import (
	"time"

	"hiops/internal/objectstore"
)

// Options carries the delivery settings a server starts with.
type Options struct {
	CredentialKey       string
	Storage             objectstore.ObjectStore
	VersionSourceDir    string
	VersionSourceBucket string
	PrecheckMaxAge      time.Duration
}
