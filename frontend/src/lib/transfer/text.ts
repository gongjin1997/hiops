import { api, type Query } from '@/lib/request/client'
import { readSlice } from './digest'
import { hashFile } from './upload'
import { checkSignal } from './worker'
import t from './messages.json'

type Snapshot = { sizeBytes: number; sha256: string }

// This threshold only controls automatic opening of a browser editor. The
// original file can always be downloaded, replaced or explicitly opened.
export const autoPreview = (file: Pick<Snapshot, 'sizeBytes'>) => file.sizeBytes <= 1024 * 1024

export async function readVerifiedText(
  path: string,
  query: Query,
  source: Snapshot,
  signal: AbortSignal,
) {
  const blob = await api.get<Blob>(path, {
    signal,
    query,
    responseType: 'blob',
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted
    },
  })
  if (
    blob.size !== source.sizeBytes ||
    (await hashFile(blob, signal)) !== source.sha256.toLowerCase()
  )
    throw new Error(t.changed)
  const bytes = await readSlice(blob)
  checkSignal(signal)
  if (bytes.byteLength !== source.sizeBytes) throw new Error(t.changed)
  return new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(bytes)
}
