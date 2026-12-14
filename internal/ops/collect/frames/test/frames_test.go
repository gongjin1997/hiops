package frames_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/ops/collect/frames"
	"hiops/internal/store"
)

func identity(data []byte) frames.Identity {
	sum := sha256.Sum256(data)
	return frames.Identity{Owner: "synthetic/fixture", Digest: hex.EncodeToString(sum[:]), Length: int64(len(data))}
}

func encode(t *testing.T, key string, data []byte) []byte {
	t.Helper()
	e, err := frames.New(key, identity(data))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = e.Seal(t.Context(), &out, bytes.NewReader(data)); err != nil || int64(out.Len()) != e.Length() {
		t.Fatal("wire size mismatch", err)
	}
	return out.Bytes()
}

func TestCollectionFrameSizesAndFailures(t *testing.T) {
	key := store.UID() + store.UID()
	for _, n := range []int{1, frames.Size - 1, frames.Size, frames.Size + 1, frames.Size * 3} {
		src := bytes.Repeat([]byte{7}, n)
		file := identity(src)
		raw := encode(t, key, src)
		var plain bytes.Buffer
		if err := file.Open(t.Context(), key, bytes.NewReader(raw), int64(len(raw)), &plain); err != nil || !bytes.Equal(plain.Bytes(), src) {
			t.Fatalf("boundary=%d", n)
		}
		for _, bad := range [][]byte{src[:n-1], append(bytes.Clone(src), 1), bytes.Repeat([]byte{8}, n)} {
			e, err := frames.New(key, file)
			if err != nil {
				t.Fatal(err)
			}
			var dst bytes.Buffer
			if e.Seal(t.Context(), &dst, bytes.NewReader(bad)) == nil || int64(dst.Len()) >= e.Length() {
				t.Fatal("bad input released the last frame")
			}
		}
	}
	f := identity([]byte("x"))
	for _, n := range []int64{-1, 0, agentproto.CollectionStreamMaxBytes + 1} {
		f.Length = n
		if _, err := frames.New(key, f); err == nil {
			t.Fatal("invalid length accepted")
		}
	}
}

func TestCollectionFrameIntegrity(t *testing.T) {
	key := store.UID() + store.UID()
	data := bytes.Repeat([]byte("synthetic"), 1+frames.Size*3/9)
	file := identity(data)
	raw := encode(t, key, data)
	second := encode(t, key, data)
	if bytes.Equal(raw, second) {
		t.Fatal("encryption reused material")
	}
	reject := func(f frames.Identity, ciphertext []byte) {
		t.Helper()
		if err := f.Open(t.Context(), key, bytes.NewReader(ciphertext), -1, io.Discard); err == nil {
			t.Fatal("invalid ciphertext accepted")
		}
	}
	start := 6 + int(binary.BigEndian.Uint16(raw[4:6]))
	stride := frames.Size + 28
	for _, at := range []int{0, 4, start - 1, start, start + stride/2, start + stride + 1, len(raw) - 1} {
		changed := bytes.Clone(raw)
		changed[at] ^= 1
		reject(file, changed)
	}
	for _, n := range []int{0, 2, start, start + stride, len(raw) - 1} {
		reject(file, raw[:n])
	}
	reject(file, append(bytes.Clone(raw), 0))
	for _, replacement := range [][]byte{raw[start+stride : start+stride*2], second[start : start+stride]} {
		mix := bytes.Clone(raw)
		copy(mix[start:], replacement)
		reject(file, mix)
	}
	other := file
	other.Owner += "/another"
	reject(other, raw)
	other = file
	other.Length--
	reject(other, raw)
	other = file
	other.Digest = identity([]byte("different")).Digest
	reject(other, raw)
	if err := file.Open(t.Context(), key, bytes.NewReader(raw), int64(len(raw)+1), io.Discard); err == nil {
		t.Fatal("wrong content length")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := file.Open(ctx, key, bytes.NewReader(raw), int64(len(raw)), io.Discard); err == nil {
		t.Fatal("canceled read")
	}
	t.Log("tampered header/tag/index, reordered or mixed frames, owner/size/digest drift, truncation and trailing bytes refused")
}
