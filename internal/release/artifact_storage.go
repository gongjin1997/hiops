package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Release artifacts uploaded through the catalog are kept as files under
// software.package_root/release-artifacts/<environment hash>/<artifact id>
// (storage_kind='local'), so neither upload nor download holds the whole file
// in memory or in the database. Files up to inlineArtifactLimit stay inline in
// software_artifacts.body: software manifests are read from there inside the
// lease transaction. Without a package root every upload stays inline, and rows
// written before this change keep being read from body.
const (
	inlineArtifactLimit = 64 << 10
	releaseArtifactDir  = "release-artifacts"
	artifactHeaderBytes = 4097
)

var (
	errArtifactTooLarge = errors.New("artifact too large")
	errArtifactStorage  = errors.New("artifact storage unavailable")
)

// releaseArtifactDirectory returns the owner-only directory for one environment's release files.
func (s *Service) releaseArtifactDirectory(project string) (string, error) {
	root, err := s.packageRoot()
	if err != nil {
		return "", err
	}
	base, err := privateDirectory(root, releaseArtifactDir, true)
	if err != nil {
		return "", err
	}
	dir, err := privateDirectory(base, ReleaseHash([]byte(project)), true)
	if err == nil {
		sweepStaleUploads(dir)
	}
	return dir, err
}

// sweepStaleUploads removes temporary upload files that a stopped process left behind.
func sweepStaleUploads(dir string) {
	leftovers, _ := filepath.Glob(filepath.Join(dir, ".incoming-*"))
	for _, name := range leftovers {
		if info, err := os.Lstat(name); err == nil && time.Since(info.ModTime()) > 24*time.Hour {
			_ = os.Remove(name)
		}
	}
}

// releaseUpload is one catalog upload read from a multipart body.
type releaseUpload struct {
	names, versions []string
	files           int
	filename        string
	temp            string
	size            int64
	sha256          string
	header          []byte
}

func (u *releaseUpload) cleanup() {
	if u.temp != "" {
		_ = os.Remove(u.temp)
	}
}

// readReleaseUpload streams the multipart body part by part. The first file part
// goes to a temporary file in dir (the system temp directory when dir is empty)
// while it is hashed, so the upload is never buffered in memory.
func readReleaseUpload(r *http.Request, dir string, limit int64) (*releaseUpload, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	u := &releaseUpload{}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return u, nil
		}
		if err != nil {
			u.cleanup()
			return nil, err
		}
		switch {
		case part.FormName() == "file" && part.FileName() != "":
			u.files++
			if u.files == 1 {
				err = u.receive(part, dir, limit)
			}
		case part.FormName() == "name" || part.FormName() == "version":
			var value []byte
			value, err = io.ReadAll(io.LimitReader(part, 4<<10))
			if part.FormName() == "name" {
				u.names = append(u.names, string(value))
			} else {
				u.versions = append(u.versions, string(value))
			}
		}
		if err == nil {
			_, err = io.Copy(io.Discard, part)
		}
		_ = part.Close()
		if err != nil {
			u.cleanup()
			return nil, err
		}
	}
}

func (u *releaseUpload) receive(part *multipart.Part, dir string, limit int64) error {
	u.filename = part.FileName()
	f, err := os.CreateTemp(dir, ".incoming-*")
	if err != nil {
		return errors.Join(errArtifactStorage, err)
	}
	u.temp = f.Name()
	sum := sha256.New()
	head := &headerWriter{}
	n, err := io.Copy(io.MultiWriter(f, sum, head), io.LimitReader(part, limit+1))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return errors.Join(errArtifactStorage, err)
	}
	if err != nil {
		return err
	}
	if n > limit {
		return errArtifactTooLarge
	}
	u.size, u.sha256, u.header = n, hex.EncodeToString(sum.Sum(nil)), head.buf
	return nil
}

// headerWriter keeps the first bytes of a stream for package format detection.
type headerWriter struct{ buf []byte }

func (h *headerWriter) Write(p []byte) (int, error) {
	if room := artifactHeaderBytes - len(h.buf); room > 0 {
		h.buf = append(h.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// readArtifactHeader returns the first bytes of a local artifact file, or nil when it cannot be read.
func readArtifactHeader(location string) []byte {
	f, err := os.Open(location)
	if err != nil {
		return nil
	}
	defer f.Close()
	buf := make([]byte, artifactHeaderBytes)
	n, _ := io.ReadFull(f, buf)
	return buf[:n]
}

type inlineContent struct{ *bytes.Reader }

func (inlineContent) Close() error { return nil }

// openCatalogArtifact opens an artifact body wherever it is stored. Inline and
// local content can seek, so downloads of them support ranges.
func (s *Service) openCatalogArtifact(ctx context.Context, project, kind, location string, size int64, body []byte) (io.ReadCloser, error) {
	switch {
	case kind == "local" && location != "":
		f, err := os.Open(location)
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() != size {
			_ = f.Close()
			return nil, errors.Join(errArtifactStorage, err)
		}
		return f, nil
	case kind == "object_store" && location != "":
		if s.OpenObjectStoreArtifact == nil {
			return nil, errArtifactStorage
		}
		return s.OpenObjectStoreArtifact(ctx, project, location)
	case body != nil:
		return inlineContent{bytes.NewReader(body)}, nil
	}
	return nil, errArtifactStorage
}

// storeArtifactFile moves a finished upload to its final place and returns that path.
func storeArtifactFile(u *releaseUpload, dir, id string) (string, error) {
	final := filepath.Join(dir, id)
	if err := os.Rename(u.temp, final); err != nil {
		return "", err
	}
	u.temp = ""
	return final, nil
}
