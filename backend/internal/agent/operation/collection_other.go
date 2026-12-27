//go:build !linux

package operation

import (
	"os"

	"hiops/internal/agentproto"
)

// File collection is built for Linux nodes only.
func collectionAccount() string { return "" }
func openCollectionFile(string, string, *agentproto.OperationWork, int64) (*os.File, error) {
	return nil, errCollectionUnreadable
}
