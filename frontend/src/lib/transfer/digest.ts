/*!
 * SHA-256 compression adapted from hash.js 1.1.7 (lib/hash/sha/256.js and common.js).
 * Fixed-size word buffers and the full 64-bit bit-length field for files beyond 512 MiB.
 * This software is licensed under the MIT License.
 *
 * Copyright Fedor Indutny, 2014.
 *
 * Permission is hereby granted, free of charge, to any person obtaining a
 * copy of this software and associated documentation files (the
 * "Software"), to deal in the Software without restriction, including
 * without limitation the rights to use, copy, modify, merge, publish,
 * distribute, sublicense, and/or sell copies of the Software, and to permit
 * persons to whom the Software is furnished to do so, subject to the
 * following conditions:
 *
 * The above copyright notice and this permission notice shall be included
 * in all copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS
 * OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
 * MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN
 * NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM,
 * DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR
 * OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE
 * USE OR OTHER DEALINGS IN THE SOFTWARE.
 */

// Reads stay block-aligned up to the last slice. No per-block allocation, no array of chunks.
export const sliceSize = 1024 * 1024
const constants = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
])
const rotate = (n: number, bits: number) => (n >>> bits) | (n << (32 - bits))

function compress(state: Uint32Array, words: Uint32Array, block: DataView, offset: number) {
  for (let i = 0; i < 16; i++) words[i] = block.getUint32(offset + i * 4)
  for (let i = 16; i < 64; i++) {
    const x = words[i - 15],
      y = words[i - 2]
    const s0 = rotate(x, 7) ^ rotate(x, 18) ^ (x >>> 3)
    const s1 = rotate(y, 17) ^ rotate(y, 19) ^ (y >>> 10)
    words[i] = words[i - 16] + s0 + words[i - 7] + s1
  }
  let a = state[0],
    b = state[1],
    c = state[2],
    d = state[3]
  let e = state[4],
    f = state[5],
    g = state[6],
    h = state[7]
  for (let i = 0; i < 64; i++) {
    const sigma1 = rotate(e, 6) ^ rotate(e, 11) ^ rotate(e, 25)
    const sigma0 = rotate(a, 2) ^ rotate(a, 13) ^ rotate(a, 22)
    const t1 = (h + sigma1 + ((e & f) ^ (~e & g)) + constants[i] + words[i]) | 0
    const t2 = (sigma0 + ((a & b) ^ (a & c) ^ (b & c))) | 0
    h = g
    g = f
    f = e
    e = (d + t1) | 0
    d = c
    c = b
    b = a
    a = (t1 + t2) | 0
  }
  state[0] += a
  state[1] += b
  state[2] += c
  state[3] += d
  state[4] += e
  state[5] += f
  state[6] += g
  state[7] += h
}

// Use the browser byte stream with one caller-owned buffer. Each read transfers the
// buffer and returns the new view. Short reads must not introduce block padding.
async function* slices(blob: Blob) {
  let reader: ReadableStreamBYOBReader
  try {
    reader = blob.stream().getReader({ mode: 'byob' })
  } catch {
    // Chromium 88 and some embedded browsers cannot provide a BYOB stream.
    for (let pos = 0; pos < blob.size; pos += sliceSize) {
      const end = Math.min(blob.size, pos + sliceSize)
      const data = await readSlice(blob.slice(pos, end))
      if (data.byteLength !== end - pos) throw new Error('Incomplete slice')
      yield new DataView(data)
    }
    return
  }
  let buffer = new ArrayBuffer(sliceSize)
  try {
    for (let pos = 0; pos < blob.size; pos += sliceSize) {
      const length = Math.min(sliceSize, blob.size - pos)
      let filled = 0
      while (filled < length) {
        const { done, value } = await reader.read(new Uint8Array(buffer, filled, length - filled))
        if (done || !value.byteLength || value.byteOffset !== filled)
          throw new Error('Incomplete slice')
        buffer = value.buffer
        filled += value.byteLength
      }
      yield new DataView(buffer, 0, length)
    }
  } finally {
    await reader.cancel()
    reader.releaseLock()
  }
}

export function readSlice(chunk: Blob): Promise<ArrayBuffer> {
  if (typeof chunk.arrayBuffer === 'function') return chunk.arrayBuffer()
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(reader.result as ArrayBuffer)
    reader.onerror = () => reject(reader.error)
    reader.readAsArrayBuffer(chunk)
  })
}

export async function digestBlob(blob: Blob, report: (processed: number) => void) {
  return digestBlocks(blob.size, slices(blob), report)
}

// Reads are aligned to 64-byte boundaries except the final block.
export async function digestBlocks(
  size: number,
  blocks: AsyncIterable<DataView>,
  report: (processed: number) => void,
) {
  const state = new Uint32Array([
    0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
  ])
  const words = new Uint32Array(64)
  const remainder = size % 64
  const final = new Uint8Array(remainder < 56 ? 64 : 128)
  let processed = 0
  for await (const block of blocks) {
    if (
      block.byteLength > size - processed ||
      (block.byteLength < size - processed && block.byteLength % 64 !== 0)
    )
      throw new Error('Invalid slice')
    let offset = 0
    for (; offset + 64 <= block.byteLength; offset += 64) compress(state, words, block, offset)
    if (offset < block.byteLength)
      final.set(new Uint8Array(block.buffer, block.byteOffset + offset, block.byteLength - offset))
    processed += block.byteLength
    report(processed)
  }
  if (processed !== size) throw new Error('Incomplete file')
  final[remainder] = 0x80
  const padding = new DataView(final.buffer)
  padding.setUint32(final.length - 8, Math.floor(size / 0x20000000))
  padding.setUint32(final.length - 4, (size * 8) >>> 0)
  for (let i = 0; i < final.length; i += 64) compress(state, words, padding, i)
  return Array.from(state, (word) => word.toString(16).padStart(8, '0')).join('')
}
