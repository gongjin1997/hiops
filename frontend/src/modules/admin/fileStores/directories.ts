import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import D from './directories.json'

export interface DirectoryInput {
  name: string
  path: string
}
export interface Directory extends DirectoryInput {
  id: string
  revision: number
}

const url = (env: string) => envApi(env, '/ops/file-collect/directories')
export const validDirectoryName = (name: string) =>
  !!name && name.trim() === name && [...name].length <= 128 && !/[\p{Cc}/\\]/u.test(name)

// 只检查是一条规范的绝对路径。目录不限位置：/、/etc、/root、/home 都能登记。
export function validDirectoryPath(path: string) {
  if (path === '/') return true
  const parts = path.slice(1).split('/')
  return (
    path.startsWith('/') &&
    !/[\p{Cc}\p{Cs}\\]/u.test(path) &&
    parts.every((part) => part && part !== '.' && part !== '..' && part.trim() === part) &&
    new TextEncoder().encode('/opt/hiops/files' + path).length <= 1024
  )
}

function check(value: unknown): asserts value {
  if (!value) throw new Error(D.readFailed)
}

function scope(row: object, env: string) {
  check(
    row &&
      typeof row === 'object' &&
      (!('envId' in row) || row.envId === env) &&
      (!('projectId' in row) || row.projectId === env),
  )
}

function directory(row: Directory, env: string): Directory {
  scope(row, env)
  const { id, name, path, revision } = row
  check(
    typeof id === 'string' &&
      !!id.trim() &&
      id !== '.' &&
      id !== '..' &&
      Number.isSafeInteger(revision) &&
      revision > 0 &&
      typeof name === 'string' &&
      validDirectoryName(name) &&
      typeof path === 'string' &&
      validDirectoryPath(path),
  )
  return { id, name, path, revision }
}

export const directories = {
  async list(env: string, signal: AbortSignal) {
    const result = await api.get<{ items: Directory[] }>(url(env), { signal })
    scope(result, env)
    check(Array.isArray(result.items))
    const items = result.items.map((row) => directory(row, env))
    check(new Set(items.map((row) => row.id)).size === items.length)
    return items
  },
  async add(env: string, input: DirectoryInput, idempotencyKey: string, signal: AbortSignal) {
    const { name, path } = input
    const result = directory(
      await api.post<Directory>(url(env), { name, path }, { idempotencyKey, signal }),
      env,
    )
    check(result.revision === 1 && result.name === name && result.path === path)
    return result
  },
  async revoke(env: string, row: Directory, idempotencyKey: string, signal: AbortSignal) {
    // DELETE 的修订在 JSON 请求体内，公共生成声明不包含此请求体。
    const result = await api.delete<Pick<Directory, 'id' | 'revision'>>(
      url(env) + '/' + enc(row.id),
      {
        body: { revision: row.revision },
        idempotencyKey,
        signal,
      },
    )
    scope(result, env)
    check(result.id === row.id && result.revision === row.revision + 1)
  },
}
