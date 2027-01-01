// 模板和组件的导出文件：`{ formatVersion: 1, template | component }`。步骤和参数的内容由服务端核对。
import type { TemplatePreview } from '@/api/schema'
import L from './exportFileMessages.json'
import { saveFile } from '@/lib/download'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'

export type TemplateFileSource = { id: string; name: string; version: string; revision: string }

export const readTemplateFile = (
  env: string,
  { id, version, revision }: TemplateFileSource,
): Promise<Blob> =>
  api.get<Blob>(envApi(env, `/deploy/templates/${enc(id)}/export`), {
    query: { version, revision },
    responseType: 'blob',
  })

export async function downloadTemplate(env: string, source: TemplateFileSource) {
  saveFile(await readTemplateFile(env, source), source.name + '-' + source.version + '.json')
}

// 保留原文，服务端才能识别重复的键和超出 JS 精度的整数。
export async function readArchive(file: File, key: 'template' | 'component', invalid: string) {
  const raw = (await file.text()).replace(/^\uFEFF/, '')
  let data
  try {
    data = JSON.parse(raw)
  } catch {
    throw new Error(invalid)
  }
  if (data?.formatVersion !== 1 || !Array.isArray(data[key]?.steps)) throw new Error(invalid)
  return new Blob([raw], { type: 'application/json' })
}

export async function previewTemplate(env: string, file: File) {
  const body = await readArchive(file, 'template', L.invalid)
  return api.post<TemplatePreview>(envApi(env, '/deploy/templates/preview'), body)
}
