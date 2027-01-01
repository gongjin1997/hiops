package artifact

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// Snapshot is a hashed, seekable copy for parsers that must validate an
// entire file before touching the target database. It is never linked to a
// deployment directory. Close releases the space, including on cancellation.
type Snapshot struct {
	file   *os.File
	size   int64
	digest [sha256.Size]byte
}

func (s *Snapshot) Reader() io.Reader          { return s.Section() }
func (s *Snapshot) Section() *io.SectionReader { return io.NewSectionReader(s.file, 0, s.size) }
func (s *Snapshot) SHA256() [sha256.Size]byte  { return s.digest }
func (s *Snapshot) Close() error               { return s.file.Close() }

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

// Spool keeps only the hash state and the current copy buffer in memory.
// The caller must close the snapshot even if parsing or validation fails.
func Spool(src io.Reader) (*Snapshot, error) {
	f, err := PrivateFile()
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(f, h), src)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	s := &Snapshot{file: f, size: size}
	h.Sum(s.digest[:0])
	return s, nil
}

func (r *Reader) Snapshot() (*Snapshot, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	s, err := Spool(r)
	if err != nil {
		return nil, err
	}
	if s.size != r.Size || hex.EncodeToString(s.digest[:]) != r.SHA256 {
		_ = s.Close()
		return nil, ErrIntegrity
	}
	return s, nil
}
