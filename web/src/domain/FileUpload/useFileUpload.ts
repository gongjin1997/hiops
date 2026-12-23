import { useEffect, useLayoutEffect, useRef, useState, type Ref } from 'react'
import { formatBytes } from '@/lib/format'
import { isApiError } from '@/lib/request/errors'
import t from './i18n/zh-CN/fileUpload.json'

export interface UploadRequest {
  signal: AbortSignal
  /** 仅在实际传输量和总量都可测时调用，单位为字节。 */
  onProgress: (loaded: number, total: number) => void
}

export interface UploadItem<T> {
  readonly file: File
  readonly status: 'sending' | 'uploaded' | 'failed' | 'stopped' | 'invalid'
  readonly percent?: number
  readonly error?: string
  readonly result?: T
}

export interface FileUploadProps<T = unknown> {
  /** 每个有效文件独立调用，批内并发。获得业务成功回执才 resolve，失败时 reject。 */
  upload: (file: File, request: UploadRequest) => Promise<T>
  /** 每个文件的上限，单位为字节。 */
  maxBytes: number
  /** 与原生 input.accept 一致，支持扩展名、具体 MIME 和 image/* 等类型。 */
  accept?: string
  multiple?: boolean
  disabled?: boolean
  variant?: 'dropzone' | 'button'
  /** 非空时禁止添加和重试，显示原因。仍可以中止正在进行的传输。 */
  disabledReason?: string
  /** 业务侧的客户端校验（如禁止 0 B 空文件、限制文件名长度）；返回错误文案时标为 invalid，不发起上传且不提供重试。 */
  validate?: (file: File) => string | undefined
  /** 指向选择触发按钮，供外层暂存区移除后恢复键盘焦点。 */
  triggerRef?: Ref<HTMLButtonElement>
  onChange?: (items: readonly UploadItem<T>[]) => void
}

export function fileKey(file: File) {
  return JSON.stringify([file.name, file.size, file.lastModified])
}

function accepts(file: File, types: string[]) {
  const name = file.name.toLowerCase()
  const mime = file.type.toLowerCase()
  return (
    !types.length ||
    types.some((type) => {
      if (type === '*/*') return true
      if (type.startsWith('.')) return name.endsWith(type)
      return type.endsWith('/*') ? mime.startsWith(type.slice(0, -1)) : mime === type
    })
  )
}

function failureMessage(error: unknown) {
  if (!isApiError(error)) return t.retryHint
  return error.fieldErrors.find((e) => e.field === 'file')?.message || error.message || t.retryHint
}

export function useFileUpload<T>({
  upload,
  maxBytes,
  accept,
  multiple = true,
  disabled: locked,
  disabledReason,
  validate,
  onChange,
}: FileUploadProps<T>) {
  const types = (accept ?? '')
    .toLowerCase()
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
  const allowed = types.length ? t.types.replace('{types}', types.join(', ')) : t.all
  const size = formatBytes(maxBytes)
  const hint = [allowed, t.limit.replace('{size}', size), !multiple && t.single]
    .filter(Boolean)
    .join(t.separator)
  const disabled =
    disabledReason ||
    (locked || !Number.isSafeInteger(maxBytes) || maxBytes <= 0 || typeof upload !== 'function'
      ? t.unavailable
      : undefined)
  const [notice, setNotice] = useState('')
  const [items, setItems] = useState<UploadItem<T>[]>([])
  // 事件之间同步登记，避免同批或连续选择同一个文件时发出两次请求。
  const entries = useRef(new Map<string, UploadItem<T>>())
  const pending = useRef(new Map<string, AbortController>())
  const reported = useRef(items)

  useEffect(() => {
    if (reported.current !== items) {
      reported.current = items
      onChange?.(items)
    }
  }, [items, onChange])

  useLayoutEffect(() => {
    const requests = pending.current
    return () => {
      for (const controller of requests.values()) controller.abort()
      requests.clear()
    }
  }, [])

  function publish() {
    setItems(Array.from(entries.current.values()))
  }

  async function send(file: File) {
    const key = fileKey(file)
    const error = !accepts(file, types)
      ? t.wrongType.replace('{types}', allowed)
      : file.size > maxBytes
        ? t.tooLarge.replace('{size}', size).replace('{excess}', formatBytes(file.size - maxBytes))
        : validate?.(file)
    if (error) {
      entries.current.set(key, { file, status: 'invalid', error })
      return
    }

    const controller = new AbortController()
    pending.current.set(key, controller)
    entries.current.set(key, { file, status: 'sending' })

    // 中止、重试、移除再选或组件卸载后，迟到的回调不再属于当前请求。
    const active = () => pending.current.get(key) === controller && !controller.signal.aborted
    const onProgress = (loaded: number, total: number) => {
      if (
        !active() ||
        !Number.isFinite(loaded) ||
        !Number.isFinite(total) ||
        total <= 0 ||
        loaded < 0 ||
        loaded > total
      )
        return
      const previous = entries.current.get(key)!.percent
      const percent = Math.floor((loaded / total) * 100)
      if (previous !== undefined && percent <= previous) return
      entries.current.set(key, { file, status: 'sending', percent })
      publish()
    }

    try {
      const task = upload(file, { signal: controller.signal, onProgress })
      if (typeof task?.then !== 'function') throw new TypeError('upload must return a Promise')
      const result = await task
      if (active()) entries.current.set(key, { file, status: 'uploaded', result })
    } catch (error) {
      if (active()) {
        entries.current.set(key, {
          file,
          status: 'failed',
          percent: entries.current.get(key)?.percent,
          error: failureMessage(error),
        })
      }
    } finally {
      if (active()) {
        pending.current.delete(key)
        publish()
      }
    }
  }

  function add(files: File[]) {
    if (disabled || !files.length) return
    let duplicates = 0
    let excess = false
    for (const file of files) {
      const key = fileKey(file)
      if (entries.current.has(key)) {
        duplicates++
        continue
      }
      if (!multiple && (files.length > 1 || entries.current.size)) {
        excess = true
        continue
      }
      void send(file)
    }
    setNotice(
      excess ? t.singleError : duplicates ? t.duplicate.replace('{count}', String(duplicates)) : '',
    )
    if (files.length > duplicates && !excess) publish()
  }

  function abort(item: UploadItem<T>) {
    const key = fileKey(item.file)
    const request = pending.current.get(key)
    if (!request || item.status !== 'sending') return
    pending.current.delete(key)
    entries.current.set(key, { file: item.file, status: 'stopped' })
    request.abort()
    publish()
  }

  function retry(item: UploadItem<T>) {
    if (disabled || entries.current.get(fileKey(item.file)) !== item) return
    if (item.status !== 'failed' && item.status !== 'stopped') return
    setNotice('')
    void send(item.file)
    publish()
  }

  function remove(item: UploadItem<T>) {
    const key = fileKey(item.file)
    if (pending.current.has(key)) return
    entries.current.delete(key)
    setNotice('')
    publish()
  }

  return { items, hint, disabled, notice, add, abort, retry, remove }
}
