export class DigestError extends Error {
  constructor(readonly invalid = false) {
    super()
  }
}

const cancelled = () => new DOMException('Aborted', 'AbortError')
export function checkSignal(signal: AbortSignal) {
  if (signal.aborted) throw cancelled()
}

export function workerDigest(blob: Blob, signal: AbortSignal, progress: (value: number) => void) {
  return new Promise<string>((resolve, reject) => {
    checkSignal(signal)
    let worker: Worker
    try {
      worker = new Worker(new URL('./digest.worker.ts', import.meta.url), { type: 'module' })
    } catch {
      reject(new DigestError())
      return
    }
    function cleanup() {
      worker.onmessage = worker.onerror = worker.onmessageerror = null
      signal.removeEventListener('abort', abort)
      worker.terminate()
    }
    function abort() {
      cleanup()
      reject(cancelled())
    }
    function fail() {
      cleanup()
      reject(new DigestError())
    }
    signal.addEventListener('abort', abort, { once: true })
    worker.onerror = (event) => {
      event.preventDefault()
      fail()
    }
    worker.onmessageerror = fail
    worker.onmessage = ({ data }) => {
      if (
        data?.failed ||
        !Number.isSafeInteger(data?.bytes) ||
        data.bytes < 0 ||
        data.bytes > blob.size
      ) {
        cleanup()
        reject(new DigestError(true))
      } else if (data.digest !== undefined) {
        cleanup()
        if (data.bytes === blob.size && typeof data.digest === 'string') resolve(data.digest)
        else reject(new DigestError(true))
      } else {
        progress(Math.min(99, Math.floor((100 * data.bytes) / blob.size)))
      }
    }
    try {
      worker.postMessage(blob)
    } catch {
      fail()
    }
  })
}
