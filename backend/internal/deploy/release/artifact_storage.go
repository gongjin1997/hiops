package release

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hiops/internal/store"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/software"
)

// 64 KiB 以内的清单随租约读取。配置软件包目录时，更大的制品按环境分目录存放。
const (
	inlineArtifactLimit = 64 << 10
	releaseArtifactDir  = "release-artifacts"
	artifactHeaderBytes = agentproto.MaxSoftwareManifest + 1
)

var (
	errArtifactTooLarge = errors.New("软件文件超过上传上限")
	errArtifactStorage  = errors.New("制品存储不可用")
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
	dir, err := privateDirectory(base, store.SHA256Hex([]byte(project)), true)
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
	textMtimeNS     *int64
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
	var text software.TextInspector
	n, err := io.Copy(io.MultiWriter(f, sum, head, &text), io.LimitReader(part, limit+1))
	if err == nil {
		err = f.Sync()
	}
	if err == nil && text.Finish() {
		var info fs.FileInfo
		if info, err = f.Stat(); err == nil {
			mtime := info.ModTime().UnixNano()
			u.textMtimeNS = &mtime
		}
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

func readArtifactHeader(location string, size int64) ([]byte, error) {
	f, err := software.OpenStored("local", location, size, nil)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, artifactHeaderBytes))
}

// 仓库下载和发布任务共用存储读取。内联文件在响应前校验，流式文件由接收端核对摘要。
func openArtifact(kind, location string, size int64, digest string, body []byte) (io.ReadCloser, error) {
	if kind == "inline" && store.SHA256Hex(body) != digest {
		return nil, software.ErrStoredContent
	}
	return software.OpenStored(kind, location, size, body)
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

type downloadConcurrencyTracker struct {
	mu     sync.Mutex
	active map[string]int
}

func (t *downloadConcurrencyTracker) acquire(releaseID string, limit int) bool {
	if limit <= 0 {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active == nil {
		t.active = map[string]int{}
	}
	if t.active[releaseID] >= limit {
		return false
	}
	t.active[releaseID]++
	return true
}

func (t *downloadConcurrencyTracker) release(releaseID string, limit int) {
	if limit <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if cur := t.active[releaseID]; cur > 1 {
		t.active[releaseID] = cur - 1
	} else {
		delete(t.active, releaseID)
	}
}
