import { digestBlob } from './digest'

// Each verification has a dedicated same-origin worker. The Blob is immutable and is never copied into one JS buffer.
self.onmessage = async ({ data }: MessageEvent<Blob>) => {
  let last = 0
  try {
    const digest = await digestBlob(data, (bytes) => {
      if (bytes - last >= 8 * 1024 * 1024) {
        self.postMessage({ bytes })
        last = bytes
      }
    })
    self.postMessage({ digest, bytes: data.size })
  } catch {
    self.postMessage({ failed: true })
  }
}
