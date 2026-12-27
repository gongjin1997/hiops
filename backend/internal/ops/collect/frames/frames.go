// Package frames implements the versioned single-object collection envelope.
// The keyring authenticates the file identity and wraps a fresh AES key.
// Frame sizes come exclusively from authenticated metadata, never the peer.
package frames

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"strconv"

	"hiops/internal/agentproto"
	"hiops/internal/keyring"
)

const (
	Size   = 256 << 10
	magic  = "FCS1"
	prefix = len(magic) + 2
	maxKey = 512
)

var ErrInvalid = errors.New("收集文件流未通过完整性验证")

type Identity struct {
	Owner  string
	Length int64
	Digest string
}

func (f Identity) valid() bool {
	if f.Owner == "" || f.Length < 1 || f.Length > agentproto.CollectionStreamMaxBytes || len(f.Digest) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(f.Digest)
	return err == nil
}

func (f Identity) aad() string {
	return magic + "/" + strconv.FormatInt(f.Length, 10) + "/" + f.Digest + "/" + f.Owner
}

func cipherFor(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, ErrInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// One wrapped key, followed by fixed-size authenticated frames (the final
// frame may be short). Each frame authenticates its position under that key.
type Encoder struct {
	file   Identity
	aead   cipher.AEAD
	header []byte
}

func New(key string, f Identity) (*Encoder, error) {
	if !f.valid() {
		return nil, ErrInvalid
	}
	var raw [32]byte
	defer clear(raw[:])
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	wrapped, err := keyring.SealBytes(key, f.aad(), raw[:])
	if err != nil || len(wrapped) > maxKey {
		return nil, ErrInvalid
	}
	aead, err := cipherFor(raw[:])
	if err != nil {
		return nil, err
	}
	h := binary.BigEndian.AppendUint16([]byte(magic), uint16(len(wrapped)))
	return &Encoder{file: f, aead: aead, header: append(h, wrapped...)}, nil
}

func (f Identity) wireSize(header, overhead int) int64 {
	return int64(header) + f.Length + ((f.Length+Size-1)/Size)*int64(overhead)
}

func (e *Encoder) Length() int64 { return e.file.wireSize(len(e.header), e.aead.Overhead()) }

func exactEnd(src io.Reader) bool {
	var extra [1]byte
	_, err := io.ReadFull(src, extra[:])
	return err == io.EOF
}

func write(dst io.Writer, p []byte) error {
	n, err := dst.Write(p)
	if err == nil && n != len(p) {
		return io.ErrShortWrite
	}
	return err
}

// Seal withholds the last frame until the exact size, EOF and digest are
// proven. A truncated or altered input cannot finish a sized S3 PUT.
func (e *Encoder) Seal(ctx context.Context, dst io.Writer, src io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := write(dst, e.header); err != nil {
		return err
	}
	plain := make([]byte, Size)
	defer clear(plain)
	sealed := make([]byte, 0, Size+e.aead.Overhead())
	hash := sha256.New()
	var index [8]byte
	for off := int64(0); off < e.file.Length; off += Size {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(e.file.Length-off, int64(Size))
		if _, err := io.ReadFull(src, plain[:n]); err != nil {
			return ErrInvalid
		}
		hash.Write(plain[:n])
		if off+n == e.file.Length && (!exactEnd(src) || hex.EncodeToString(hash.Sum(nil)) != e.file.Digest) {
			return ErrInvalid
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		binary.BigEndian.PutUint64(index[:], uint64(off/Size))
		sealed = e.aead.Seal(sealed[:0], nil, plain[:n], index[:])
		if err := write(dst, sealed); err != nil {
			return err
		}
	}
	return nil
}

// Open verifies the wrapped key, frame sequence, exact trailing boundary
// and entire digest. Use io.Discard on unverified input. Only a second pass
// over the same private, already verified ciphertext may write to a client.
func (f Identity) Open(ctx context.Context, key string, src io.Reader, wireSize int64, dst io.Writer) error {
	if !f.valid() {
		return ErrInvalid
	}
	var h [prefix]byte
	if _, err := io.ReadFull(src, h[:]); err != nil || string(h[:len(magic)]) != magic {
		return ErrInvalid
	}
	size := int(binary.BigEndian.Uint16(h[len(magic):]))
	if size == 0 || size > maxKey {
		return ErrInvalid
	}
	wrapped := make([]byte, size)
	if _, err := io.ReadFull(src, wrapped); err != nil {
		return ErrInvalid
	}
	raw, err := keyring.OpenBytes(key, f.aad(), wrapped)
	if err != nil {
		return ErrInvalid
	}
	defer clear(raw)
	aead, err := cipherFor(raw)
	if err != nil {
		return ErrInvalid
	}
	if wireSize >= 0 && wireSize != f.wireSize(prefix+size, aead.Overhead()) {
		return ErrInvalid
	}
	sealed := make([]byte, Size+aead.Overhead())
	plain := make([]byte, 0, Size)
	defer clear(plain[:cap(plain)])
	hash := sha256.New()
	var index [8]byte
	for off := int64(0); off < f.Length; off += Size {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(f.Length-off, int64(Size))
		frame := sealed[:int(n)+aead.Overhead()]
		if _, err = io.ReadFull(src, frame); err != nil {
			return ErrInvalid
		}
		binary.BigEndian.PutUint64(index[:], uint64(off/Size))
		plain, err = aead.Open(plain[:0], nil, frame, index[:])
		if err != nil || int64(len(plain)) != n {
			return ErrInvalid
		}
		hash.Write(plain)
		if off+n == f.Length && (!exactEnd(src) || hex.EncodeToString(hash.Sum(nil)) != f.Digest) {
			return ErrInvalid
		}
		if err = write(dst, plain); err != nil {
			return err
		}
	}
	return nil
}
