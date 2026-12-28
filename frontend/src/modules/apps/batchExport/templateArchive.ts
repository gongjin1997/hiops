import { saveFile } from '@/lib/download'
import { isApiError } from '@/lib/request/errors'
import { readTemplateFile, type TemplateFileSource } from '../exportFile'

type ReadResult =
  { state: 'verified'; bytes: Uint8Array } | { state: 'denied' | 'failed' | 'stale' }
export type ExportState = ReadResult['state'] | 'reading'

// 只保留单层文件名，序号同时避开同名、截短、大小写及规范化后的重名。
function part(value: string) {
  const normalized = value
    .normalize('NFC')
    .replace(/[^\p{L}\p{N}._-]+/gu, '_')
    .replace(/\.{2,}/g, '_')
  return (
    Array.from(normalized)
      .slice(0, 24)
      .join('')
      .replace(/^[._-]+|[._-]+$/g, '') || 'template'
  )
}

export function entryName(row: TemplateFileSource, index: number) {
  return [String(index + 1).padStart(3, '0'), part(row.name), part(row.version)].join('-') + '.json'
}

export async function readExport(env: string, source: TemplateFileSource): Promise<ReadResult> {
  try {
    const file = await readTemplateFile(env, source)
    return { state: 'verified', bytes: new Uint8Array(await file.arrayBuffer()) }
  } catch (error) {
    if (isApiError(error)) {
      if ([401, 403].includes(error.status)) return { state: 'denied' }
      if (error.status === 404) return { state: 'stale' }
    }
    return { state: 'failed' }
  }
}

export async function prepareArchive(entries: Record<string, Uint8Array>) {
  const { zipSync } = await import('fflate')
  return new Blob([zipSync(entries, { level: 0 })], { type: 'application/zip' })
}

export const requestDownload = (archive: Blob) => saveFile(archive, 'templates.zip')
