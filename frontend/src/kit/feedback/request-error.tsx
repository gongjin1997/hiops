import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { msg } from '@/i18n'
import { copyText } from '@/lib/compat/clipboard'
import { isApiError } from '@/lib/request/errors'

/*
 * 服务内部错误：不把原文给用户，只给一个能报给管理员的请求编号，旁边可以复制完整编号。
 */

const t = msg.common.errors

function safeId(value: unknown): value is string {
  return (
    typeof value === 'string' &&
    /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(value) &&
    !/^(?:hiops_(?:pat|sa)_|eyJ[^.]*\.)/i.test(value)
  )
}

function shortMessage(id: string) {
  const short = /^req_[a-f0-9]{24}$/.test(id) ? id.slice(4, 12) : id.slice(0, 8)
  return t.requestFailed(short)
}

// 表单以字符串传递错误。只识别本地生成的完整两行，不从服务端消息里猜编号。
const separator = `\n${t.fullRequestId} `
const numberedText = (id: string) => shortMessage(id) + separator + id

export function internalError(
  error: unknown,
): { text: string; content?: React.ReactElement } | undefined {
  if (!isApiError(error) || error.status !== 500) return
  if (!Object.prototype.hasOwnProperty.call(error.details, 'requestId')) return { text: t.internal }
  const id = error.details.requestId
  if (!safeId(id)) return { text: t.invalidRequestId }
  return { text: numberedText(id), content: <RequestError key={id} id={id} /> }
}

/** 一次失败说给人看的话：服务端给了中文就用它，内部错误给请求编号，没收到响应说网络问题。 */
export function errorContent(error: unknown): React.ReactNode {
  if (isApiError(error)) {
    const failure = internalError(error)
    if (failure) return failure.content ?? failure.text
    if (error.message) return error.message
    return error.status >= 500
      ? t.serviceUnavailable(error.status)
      : t.operationFailed(error.status)
  }
  return error instanceof Error && error.message ? error.message : t.network
}

export function renderErrorText(text: React.ReactNode): React.ReactNode {
  if (typeof text !== 'string') return text
  const offset = text.indexOf(separator)
  if (offset < 0) return text
  const id = text.slice(offset + separator.length)
  if (!safeId(id) || text !== numberedText(id)) return text
  return <RequestError key={id} id={id} />
}

function RequestError({ id }: { id: string }) {
  const [state, setState] = React.useState<'idle' | 'copying' | 'copied' | 'manual'>('idle')
  const copy = async () => {
    if (state === 'copying') return
    setState('copying')
    setState((await copyText(id)) ? 'copied' : 'manual')
  }
  return (
    <span className="break-words">
      {shortMessage(id)}{' '}
      <Button
        variant="link"
        aria-disabled={state === 'copying'}
        onClick={() => void copy()}
        className="text-[length:inherit]"
      >
        {t.copyRequestId}
      </Button>{' '}
      <span role="status">
        {state === 'copying' && t.copying}
        {state === 'copied' && msg.common.copied}
        {state === 'manual' && t.manualCopy}
      </span>
      {state === 'manual' && (
        <Input
          size="sm"
          className="mt-1 font-mono"
          aria-label={t.fullRequestId}
          readOnly
          value={id}
          autoComplete="off"
          autoFocus
          onFocus={(e) => e.currentTarget.select()}
          onKeyDown={(e) => {
            if (e.key !== 'Enter') return
            e.preventDefault()
            e.stopPropagation()
          }}
        />
      )}
    </span>
  )
}
