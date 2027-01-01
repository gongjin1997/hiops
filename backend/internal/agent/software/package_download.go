package software

import (
	"context"
	"errors"
	"os"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func (a *Manager) prepareSoftwareCache(ctx context.Context, w *agentproto.ReleaseWork, cache, payload string) error {
	pkg, err := decodeElasticPackage(payload)
	if err != nil {
		return err
	}
	existing, err := openSoftwareCache(cache, pkg.SHA512)
	if err == nil {
		return existing.Close()
	}
	if !errors.Is(err, os.ErrNotExist) {
		return errSoftwareCache
	}
	// A competing installer may have populated the same digest meanwhile.
	// Preserve its entry and let extraction independently verify the bytes.
	err = a.DownloadTo(ctx, cache, pkg.SHA512+".tar.gz", agentproto.TaskPath(w.TaskID)+agentproto.TaskSoftwarePackage, w.LeaseToken, -1, pkg.SHA512, false)
	if err == nil || errors.Is(err, os.ErrExist) {
		return nil
	}
	if isTemporaryStageErr(err) || errors.Is(err, transport.ErrDownloadSpace) {
		return err
	}
	return errSoftwareCache
}
