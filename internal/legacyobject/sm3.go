package legacyobject

import (
	"encoding/binary"
	"hash"
	"math/bits"
)

// GB/T 32905-2016 SM3 initial vector.
var sm3IV = [8]uint32{
	0x7380166f, 0x4914b2b9, 0x172442d7, 0xda8a0600,
	0xa96f30bc, 0x163138aa, 0xe38dee4d, 0xb0fb0e4e,
}

type sm3Digest struct {
	v   [8]uint32
	buf [64]byte
	n   int
	len uint64
}

// NewSM3 returns a hash.Hash computing the GB/T 32905-2016 SM3 checksum.
func NewSM3() hash.Hash {
	d := &sm3Digest{}
	d.Reset()
	return d
}

func (d *sm3Digest) Reset() {
	d.v = sm3IV
	d.n = 0
	d.len = 0
}

func (d *sm3Digest) Size() int      { return 32 }
func (d *sm3Digest) BlockSize() int { return 64 }

func (d *sm3Digest) Write(p []byte) (int, error) {
	nn := len(p)
	d.len += uint64(nn)
	if d.n > 0 {
		copied := copy(d.buf[d.n:], p)
		d.n += copied
		p = p[copied:]
		if d.n == 64 {
			d.compress(d.buf[:])
			d.n = 0
		}
	}
	for len(p) >= 64 {
		d.compress(p[:64])
		p = p[64:]
	}
	if len(p) > 0 {
		d.n = copy(d.buf[:], p)
	}
	return nn, nil
}

func (d *sm3Digest) Sum(in []byte) []byte {
	c := *d
	var pad [64]byte
	pad[0] = 0x80
	rem := c.len % 64
	if rem < 56 {
		_, _ = c.Write(pad[:56-rem])
	} else {
		_, _ = c.Write(pad[:64+56-rem])
	}
	var lengthBuf [8]byte
	binary.BigEndian.PutUint64(lengthBuf[:], d.len*8)
	_, _ = c.Write(lengthBuf[:])
	var out [32]byte
	for i := 0; i < 8; i++ {
		binary.BigEndian.PutUint32(out[i*4:], c.v[i])
	}
	return append(in, out[:]...)
}

func sm3P0(x uint32) uint32 { return x ^ bits.RotateLeft32(x, 9) ^ bits.RotateLeft32(x, 17) }
func sm3P1(x uint32) uint32 { return x ^ bits.RotateLeft32(x, 15) ^ bits.RotateLeft32(x, 23) }

func (d *sm3Digest) compress(block []byte) {
	var w [68]uint32
	for i := 0; i < 16; i++ {
		w[i] = binary.BigEndian.Uint32(block[i*4:])
	}
	for j := 16; j < 68; j++ {
		w[j] = sm3P1(w[j-16]^w[j-9]^bits.RotateLeft32(w[j-3], 15)) ^ bits.RotateLeft32(w[j-13], 7) ^ w[j-6]
	}
	a, b, c, dd, e, f, g, h := d.v[0], d.v[1], d.v[2], d.v[3], d.v[4], d.v[5], d.v[6], d.v[7]
	for j := 0; j < 64; j++ {
		var t uint32 = 0x79cc4519
		if j >= 16 {
			t = 0x7a879d8a
		}
		ss1 := bits.RotateLeft32(bits.RotateLeft32(a, 12)+e+bits.RotateLeft32(t, j%32), 7)
		ss2 := ss1 ^ bits.RotateLeft32(a, 12)
		var ff, gg uint32
		if j < 16 {
			ff = a ^ b ^ c
			gg = e ^ f ^ g
		} else {
			ff = (a & b) | (a & c) | (b & c)
			gg = (e & f) | (^e & g)
		}
		tt1 := ff + dd + ss2 + (w[j] ^ w[j+4])
		tt2 := gg + h + ss1 + w[j]
		dd = c
		c = bits.RotateLeft32(b, 9)
		b = a
		a = tt1
		h = g
		g = bits.RotateLeft32(f, 19)
		f = e
		e = sm3P0(tt2)
	}
	d.v[0] ^= a
	d.v[1] ^= b
	d.v[2] ^= c
	d.v[3] ^= dd
	d.v[4] ^= e
	d.v[5] ^= f
	d.v[6] ^= g
	d.v[7] ^= h
}
