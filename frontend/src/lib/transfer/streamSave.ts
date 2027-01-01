import { digestBlocks, sliceSize } from './digest'
import { checkSignal } from './worker'

export class InvalidStream extends Error {}

type FilePicker = {
  showSaveFilePicker?: (options: { suggestedName: string }) => Promise<FileSystemFileHandle>
}
const browser = window as Window & FilePicker
export function canStreamToDisk() {
  return typeof browser.showSaveFilePicker === 'function' && typeof ReadableStream === 'function'
}
export function pickDestination(suggestedName: string) {
  return browser.showSaveFilePicker!({ suggestedName })
}

// A browser writes to a private swap file. Only close commits it. A short read,
// a changed receipt, cancellation or digest failure discards all pending writes.
export async function saveVerified(
  handle: FileSystemFileHandle,
  body: ReadableStream<Uint8Array>,
  size: number,
  sha256: string,
  signal: AbortSignal,
  progress: (percent: number) => void,
  validate: () => void,
) {
  const reader = body.getReader()
  const cancel = () => void reader.cancel().catch(() => {})
  signal.addEventListener('abort', cancel, { once: true })
  let dest: FileSystemWritableFileStream | undefined
  try {
    checkSignal(signal)
    const stream = await handle.createWritable()
    dest = stream
    const digest = await digestBlocks(size, blocks(reader, stream, size, signal), (bytes) => {
      progress(Math.min(99, Math.floor((100 * bytes) / size)))
    })
    checkSignal(signal)
    if (digest !== sha256) throw new InvalidStream()
    validate()
    await stream.close()
  } catch (error) {
    await dest?.abort().catch(() => {})
    cancel()
    throw error
  } finally {
    signal.removeEventListener('abort', cancel)
    reader.releaseLock()
  }
}

async function* blocks(
  reader: ReadableStreamDefaultReader<Uint8Array>,
  dest: FileSystemWritableFileStream,
  size: number,
  signal: AbortSignal,
) {
  const buffer = new Uint8Array(sliceSize)
  let used = 0
  let remaining = size
  for (;;) {
    checkSignal(signal)
    const { done, value } = await reader.read()
    checkSignal(signal)
    if (done) break
    if (value.byteLength > remaining) throw new InvalidStream()
    remaining -= value.byteLength
    for (let at = 0; at < value.byteLength;) {
      const bytes = Math.min(buffer.length - used, value.byteLength - at)
      buffer.set(value.subarray(at, at + bytes), used)
      used += bytes
      at += bytes
      if (used === buffer.length) {
        checkSignal(signal)
        await dest.write(buffer)
        yield new DataView(buffer.buffer)
        used = 0
      }
    }
  }
  if (remaining !== 0) throw new InvalidStream()
  if (used > 0) {
    await dest.write(buffer.subarray(0, used))
    yield new DataView(buffer.buffer, 0, used)
  }
}
