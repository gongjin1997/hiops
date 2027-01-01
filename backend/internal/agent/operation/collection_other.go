//go:build !linux

package operation

import (
	"os"
)

// File collection is built for Linux nodes only.
func collectionAccount() string { return "" }
func openCollectionFile(string, string) (*os.File, error) {
	return nil, errCollectionUnreadable
}
