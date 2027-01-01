// Package frames binds each private collection block to its job, byte offset,
// whole-file length and digest using the platform's authenticated keyring.
package frames

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"hiops/internal/artifact"
	"hiops/internal/keyring"
)

// Only the envelope overhead is bounded, independently of file size.
const MaxSealed = artifact.BlockBytes + 512

var ErrInvalid = errors.New("收集文件流未通过完整性验证")

type Identity struct {
	Owner  string
	Length int64
	Digest string
}

func (f Identity) valid() bool {
	if f.Owner == "" || f.Length < 1 || len(f.Digest) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(f.Digest)
	return err == nil
}

func (f Identity) owner(offset int64) string {
	return fmt.Sprintf("collection/%d/%d/%s/%s", offset, f.Length, f.Digest, f.Owner)
}

// Seal withholds the last block until EOF and the whole-file digest are
// confirmed. Failure never publishes a partial collection.
func (f Identity) Seal(ctx context.Context, key string, src io.Reader, put func(int64, []byte) ([]byte, error)) error {
	if !f.valid() {
		return ErrInvalid
	}
	plain := make([]byte, min(int64(artifact.BlockBytes), f.Length))
	defer clear(plain)
	sum := sha256.New()
	for offset := int64(0); offset < f.Length; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(int64(artifact.BlockBytes), f.Length-offset)
		if _, err := io.ReadFull(src, plain[:n]); err != nil {
			return ErrInvalid
		}
		sum.Write(plain[:n])
		if offset+n == f.Length {
			var extra [1]byte
			if _, err := io.ReadFull(src, extra[:]); err != io.EOF || hex.EncodeToString(sum.Sum(nil)) != f.Digest {
				return ErrInvalid
			}
		}
		data, err := keyring.SealBytes(key, f.owner(offset), plain[:n])
		if err != nil {
			return ErrInvalid
		}
		// Read back the stored object before advancing to the next block.
		// A lost acknowledgment can leave an earlier, independently sealed
		// copy. In that case authenticate it and compare the exact bytes.
		stored, err := put(offset/artifact.BlockBytes, data)
		if err != nil {
			return err
		}
		if !bytes.Equal(stored, data) {
			previous, err := keyring.OpenBytes(key, f.owner(offset), stored)
			match := err == nil && bytes.Equal(previous, plain[:n])
			clear(previous)
			if !match {
				return ErrInvalid
			}
		}
		offset += n
	}
	return nil
}

// Open verifies every block before use and checks the whole digest before
// releasing the tail. The first pass uses io.Discard, optionally saving the
// exact ciphertext to a private snapshot for a later, authorized download.
func (f Identity) Open(ctx context.Context, key string, get func(int64) ([]byte, error), dst io.Writer) error {
	if !f.valid() {
		return ErrInvalid
	}
	sum := sha256.New()
	for offset := int64(0); offset < f.Length; {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := get(offset / artifact.BlockBytes)
		if err != nil {
			return err
		}
		n := min(int64(artifact.BlockBytes), f.Length-offset)
		if len(data) > MaxSealed {
			return ErrInvalid
		}
		plain, err := keyring.OpenBytes(key, f.owner(offset), data)
		if err != nil || int64(len(plain)) != n {
			return ErrInvalid
		}
		sum.Write(plain)
		if offset+n == f.Length && hex.EncodeToString(sum.Sum(nil)) != f.Digest {
			clear(plain)
			return ErrInvalid
		}
		written, err := dst.Write(plain)
		clear(plain)
		if err != nil {
			return err
		}
		if int64(written) != n {
			return io.ErrShortWrite
		}
		offset += n
	}
	return nil
}

func Save(dst io.Writer, data []byte) error {
	if err := binary.Write(dst, binary.BigEndian, uint32(len(data))); err != nil {
		return err
	}
	n, err := dst.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

func Read(src io.Reader) func(int64) ([]byte, error) {
	return func(_ int64) ([]byte, error) {
		var n uint32
		if binary.Read(src, binary.BigEndian, &n) != nil || n == 0 || n > MaxSealed {
			return nil, ErrInvalid
		}
		data := make([]byte, n)
		_, err := io.ReadFull(src, data)
		return data, err
	}
}
