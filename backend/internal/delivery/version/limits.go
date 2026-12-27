package version

import "sync/atomic"

// maxArtifactBytes caps one artifact file of an imported version (10 GiB).
var maxArtifactBytes atomic.Int64

func init() { maxArtifactBytes.Store(10 << 30) }

// SetMaxArtifactBytesForTest lowers the cap and returns how to restore it.
func SetMaxArtifactBytesForTest(n int64) (restore func()) {
	old := maxArtifactBytes.Swap(n)
	return func() { maxArtifactBytes.Store(old) }
}
