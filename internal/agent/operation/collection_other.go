//go:build !linux

package operation

import (
	"os"

	"hiops/internal/agentproto"
)

// The guarded read requires kernel-enforced resolution and verified IDs.
func (a *agent) collectionRoot() (*os.File, string) { return nil, "" }
func openCollectionFile(*os.File, *agentproto.OperationWork, int64) (*os.File, error) {
	return nil, errCollectionFile
}
func (a *agent) registeredCollectionRoot(string) (*os.File, error) { return nil, errCollectionFile }
