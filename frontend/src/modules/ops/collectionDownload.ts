import {
  canStreamToDisk,
  pickDestination,
  saveVerified,
  InvalidStream,
} from '@/lib/transfer/streamSave'
import { checkSignal, DigestError, workerDigest } from '@/lib/transfer/worker'
import { collectedFileResponse } from '@/lib/request/collectedFile'
import { collectionPath } from './api'
import type { FileReceipt } from './collection'
import T from './i18n/zh-CN/collect.json'

export class VerificationError extends Error {}
const mime = 'application/octet-stream'

// Bound the contiguous buffer used by WebCrypto. Larger files are hashed in a worker.
export const inlineDigestLimit = 8 * 1024 * 1024

export function capability(size: number) {
  if (!globalThis.crypto?.subtle || globalThis.isSecureContext === false) return T.insecure
  if (typeof AbortController !== 'function' || typeof AbortSignal !== 'function')
    return T.unsupportedSave
  if (size > inlineDigestLimit && canStreamToDisk()) return ''
  if (
    typeof Blob !== 'function' ||
    typeof URL.createObjectURL !== 'function' ||
    typeof URL.revokeObjectURL !== 'function' ||
    typeof HTMLAnchorElement !== 'function' ||
    !('download' in HTMLAnchorElement.prototype) ||
    typeof Blob.prototype.arrayBuffer !== 'function'
  )
    return T.unsupportedSave
  if (size > inlineDigestLimit && typeof Worker !== 'function') return T.unsupported
  return ''
}

export async function verifyCollection(
  env: string,
  run: string,
  target: string,
  receipt: Pick<FileReceipt, 'size' | 'sha256' | 'expiresAt'>,
  signal: AbortSignal,
  progress: (value: number) => void,
  current: () => boolean = () => true,
): Promise<Blob | undefined> {
  const { size, sha256, expiresAt } = receipt
  const until = Date.parse(expiresAt)
  const check = () => {
    checkSignal(signal)
    if (!Number.isFinite(until) || Date.now() >= until) throw new VerificationError(T.expired)
  }
  check()
  if (!Number.isSafeInteger(size) || size <= 0 || !/^[a-f0-9]{64}$/.test(sha256)) {
    throw new VerificationError(T.badFile)
  }
  const unsupported = capability(size)
  if (unsupported) throw new VerificationError(unsupported)
  const large = size > inlineDigestLimit
  // The save picker must run during the original user gesture.
  const handle = large && canStreamToDisk() ? await pickDestination('collection.bin') : undefined
  check()
  if (!current()) throw new VerificationError(T.unavailableFile)
  const response = await collectedFileResponse(collectionPath(env, run, target), signal)
  const length = response.headers.get('Content-Length')
  const etag = response.headers.get('ETag')
  if (
    response.status !== 200 ||
    response.redirected ||
    (response.headers.get('Content-Encoding') ?? 'identity') !== 'identity' ||
    response.headers.get('Content-Type') !== mime ||
    response.headers.has('Content-Range') ||
    length !== String(size) ||
    etag !== '"' + sha256 + '"'
  ) {
    await response.body?.cancel().catch(() => {})
    throw new VerificationError(T.badFile)
  }
  check()
  if (handle) {
    if (!response.body) throw new VerificationError(T.badFile)
    try {
      await saveVerified(handle, response.body, size, sha256, signal, progress, () => {
        check()
        if (!current()) throw new VerificationError(T.unavailableFile)
      })
    } catch (error) {
      if (error instanceof InvalidStream) throw new VerificationError(T.badFile)
      throw error
    }
    return
  }
  const blob = await response.blob()
  check()
  if (blob.type !== mime || blob.size !== size) throw new VerificationError(T.badFile)
  progress(0)
  let digest: string
  if (large) {
    try {
      digest = await workerDigest(blob, signal, progress)
    } catch (error) {
      if (error instanceof DigestError)
        throw new VerificationError(error.invalid ? T.badFile : T.unsupported)
      throw error
    }
  } else {
    const data = await blob.arrayBuffer()
    check()
    const raw = await crypto.subtle.digest('SHA-256', data)
    digest = Array.from(new Uint8Array(raw), (n) => n.toString(16).padStart(2, '0')).join('')
  }
  check()
  if (digest !== sha256) throw new VerificationError(T.badFile)
  return blob
}
