package software

import (
	"context"
	"errors"
	"os"
	"path/filepath"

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
	// Create the private temporary file first. Read-only offline caches work
	// with an existing entry and should never cause a network write or fetch.
	tmp, err := os.CreateTemp(cache, ".hiops-package-")
	if err != nil {
		return errSoftwareCache
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	if err := a.Download(ctx, agentproto.TaskPath(w.TaskID)+agentproto.TaskSoftwarePackage, w.LeaseToken, tmp, -1, pkg.SHA512); err != nil {
		if isTemporaryStageErr(err) {
			return err
		}
		return errSoftwareCache
	}
	if err := tmp.Sync(); err != nil {
		return errSoftwareCache
	}
	if err := tmp.Close(); err != nil || ctx.Err() != nil {
		return errSoftwareCache
	}
	// A competing installer may have populated the same digest meanwhile.
	// Preserve its entry and let extraction independently verify the bytes.
	target := filepath.Join(cache, pkg.SHA512+".tar.gz")
	if err := os.Link(tmp.Name(), target); err != nil && !errors.Is(err, os.ErrExist) {
		return errSoftwareCache
	}
	if err := transport.SyncDirectory(cache); err != nil {
		return errSoftwareCache
	}
	return nil
}
