// 模板和组件的导出文件：`{ formatVersion: 1, template | component }`。步骤和参数的内容由服务端核对。
import type { DeployTemplateImportRequest } from '@/api/schema'
import { saveFile } from '@/lib/download'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import T from './exportFileMessages.json'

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

export async function readArchive<T>(file: File, key: keyof T, invalid: string): Promise<T> {
  let data
  try {
    data = JSON.parse((await file.text()).replace(/^\uFEFF/, ''))
  } catch {
    throw new Error(invalid)
  }
  if (data?.formatVersion !== 1 || !Array.isArray(data[key]?.steps)) throw new Error(invalid)
  return data
}

export async function parseTemplateFile(file: File): Promise<DeployTemplateImportRequest> {
  const { template } = await readArchive<DeployTemplateImportRequest>(file, 'template', T.invalid)
  return { formatVersion: 1, template }
}
