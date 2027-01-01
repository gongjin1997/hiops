package frames_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/ops/collect/frames"
	"hiops/internal/store"
)

func identity(data []byte) frames.Identity {
	return frames.Identity{Owner: "synthetic/fixture", Digest: store.SHA256Hex(data), Length: int64(len(data))}
}

func encode(t *testing.T, key string, data []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	err := identity(data).Seal(t.Context(), key, bytes.NewReader(data), func(_ int64, b []byte) ([]byte, error) { return b, frames.Save(&out, b) })
	if err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestCollectionFrameSizesAndFailures(t *testing.T) {
	key := store.UID() + store.UID()
	for _, n := range []int{1, artifact.BlockBytes - 1, artifact.BlockBytes, artifact.BlockBytes + 1, artifact.BlockBytes * 2} {
		data := bytes.Repeat([]byte{7}, n)
		file := identity(data)
		raw := encode(t, key, data)
		var dst bytes.Buffer
		if err := file.Open(t.Context(), key, frames.Read(bytes.NewReader(raw)), &dst); err != nil || !bytes.Equal(dst.Bytes(), data) {
			t.Fatalf("boundary %d: %v", n, err)
		}
		for _, bad := range [][]byte{data[:n-1], append(bytes.Clone(data), 1), bytes.Repeat([]byte{8}, n)} {
			var parts int
			if file.Seal(t.Context(), key, bytes.NewReader(bad), func(i int64, b []byte) ([]byte, error) { parts++; return b, nil }) == nil || parts > (n-1)/artifact.BlockBytes {
				t.Fatal("bad input released last frame")
			}
		}
	}
	f := identity([]byte("x"))
	for _, n := range []int64{-1, 0} {
		f.Length = n
		if err := f.Seal(t.Context(), key, bytes.NewReader(nil), nil); err == nil {
			t.Fatal("invalid length accepted")
		}
	}
}

func TestCollectionFrameIntegrity(t *testing.T) {
	key := store.UID() + store.UID()
	data := bytes.Repeat([]byte{44}, 2*artifact.BlockBytes)
	f := identity(data)
	raw := encode(t, key, data)
	if bytes.Equal(raw, encode(t, key, data)) {
		t.Fatal("reused ciphertext")
	}
	reject := func(file frames.Identity, wire []byte) {
		t.Helper()
		if err := file.Open(t.Context(), key, frames.Read(bytes.NewReader(wire)), io.Discard); err == nil {
			t.Fatal("accepted invalid object")
		}
	}
	for _, at := range []int{0, 4, len(raw) / 2, len(raw) - 1} {
		changed := bytes.Clone(raw)
		changed[at] ^= 1
		reject(f, changed)
		reject(f, raw[:at])
	}
	half := len(raw) / 2
	reject(f, append(bytes.Clone(raw[half:]), raw[:half]...))
	reject(f, append(bytes.Clone(raw[:half]), raw[:half]...))
	other := f
	other.Owner += "/different"
	reject(other, raw)
	other = f
	other.Digest = store.SHA256Hex(nil)
	reject(other, raw)
	other = f
	other.Length--
	reject(other, raw)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.Open(ctx, key, frames.Read(bytes.NewReader(raw)), io.Discard); err == nil {
		t.Fatal("canceled")
	}
}
