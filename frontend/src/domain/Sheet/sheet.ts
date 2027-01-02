// 表格导入、导出的接口（服务端 backend/internal/sheet）：每种对象都是同样的三个地址，只差前缀。
import { msg } from '@/i18n'
import type { SheetImportLine as ImportLine, SheetImportResult as ImportResult } from '@/api/schema'
import { envApi } from '@/lib/env'
import { saveFile } from '@/lib/download'
import { api, type Query } from '@/lib/request/client'

export type { ImportLine, ImportResult }

/** 服务端 backend/internal/sheet 的上传上限。 */
export const maxSheetBytes = 64 * 1024 * 1024

export interface SheetSource {
  /** 接口前缀，如 /hosts */
  path: string
  /** 导出和模板的文件名、对话框标题里的名称，如“主机资产” */
  label: string
  /** 服务端筛选条件，不带页码和每页条数。 */
  filter?: Query
}

/** 指定编号时按选择导出，否则导出满足筛选条件的所有页。 */
export async function exportSheet(env: string, source: SheetSource, ids?: string[]) {
  const book = await api.post<Blob>(envApi(env, `${source.path}/export`), ids ? { ids } : {}, {
    query: ids ? undefined : source.filter,
    responseType: 'blob',
  })
  saveFile(book, `${source.label}.xlsx`)
}

export async function saveTemplate(env: string, source: SheetSource) {
  const book = await api.get<Blob>(envApi(env, `${source.path}/import-template`), {
    responseType: 'blob',
  })
  saveFile(book, msg.sheet.templateFile(source.label))
}

/** 不带 previewId 是核对，什么都不改；带上核对时给的编号才真的写入。 */
export function importSheet(
  env: string,
  source: SheetSource,
  file: File,
  previewId?: string,
  signal?: AbortSignal,
) {
  const body = new FormData()
  body.append('file', file)
  if (previewId) body.append('previewId', previewId)
  return api.post<ImportResult>(envApi(env, `${source.path}/import`), body, { signal })
}
