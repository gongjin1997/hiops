package artifact

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// Snapshot is a verified, seekable copy for parsers that must validate an
// entire file before touching the target database. It is never linked to a
// deployment directory. Close releases the space, including on cancellation.
type Snapshot struct {
	file *os.File
	size int64
}

func (s *Snapshot) Reader() io.Reader { return io.NewSectionReader(s.file, 0, s.size) }
func (s *Snapshot) Close() error      { return s.file.Close() }

// PrivateFile returns an unlinked spool. The server sets TMPDIR to the
// instance staging volume. Closing the handle or exiting releases the file.
func PrivateFile() (*os.File, error) {
	f, err := os.CreateTemp("", "hiops-file-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

func (r *Reader) Snapshot() (*Snapshot, error) {
	f, err := PrivateFile()
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	if _, err = r.Seek(0, io.SeekStart); err == nil {
		var n int64
		n, err = io.Copy(io.MultiWriter(f, h), r)
		if err == nil && (n != r.Size || hex.EncodeToString(h.Sum(nil)) != r.SHA256) {
			err = ErrIntegrity
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Snapshot{file: f, size: r.Size}, nil
}
