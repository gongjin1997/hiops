package software

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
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

	res, err := a.Request(ctx, http.MethodGet, agentproto.TaskPath(w.TaskID)+agentproto.TaskSoftwarePackage, w.LeaseToken, nil)
	if err != nil {
		return errSoftwareCache
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength == 0 || res.ContentLength > agentproto.MaxSoftwareArchive {
		return errSoftwareCache
	}
	digest := sha512.New()
	n, err := io.Copy(io.MultiWriter(tmp, digest), io.LimitReader(res.Body, agentproto.MaxSoftwareArchive+1))
	if err != nil || n == 0 || n > agentproto.MaxSoftwareArchive || res.ContentLength >= 0 && n != res.ContentLength ||
		hex.EncodeToString(digest.Sum(nil)) != pkg.SHA512 {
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
