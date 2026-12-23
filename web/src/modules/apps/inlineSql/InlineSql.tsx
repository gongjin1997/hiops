import { useState } from 'react'
import { CodeEditor } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import L from './messages.json'
import { Hint, Notice } from '@/kit'

const limit = 2000
// 与数据库脚本保存校验 utf8.RuneCountInString 一致，计入空白及换行。
const count = (value: string) => Array.from(value).length
export const tooLong = (value: string) => count(value) > limit

type Props = {
  value: string
  readOnly?: boolean
  draft?: boolean
  onChange: (value: string) => void
}

export function InlineSql({ value, readOnly, draft, onChange }: Props) {
  const [reset, setReset] = useState(0)
  const [rejected, setRejected] = useState<string>()
  const display = value.replace(/\r\n?/g, '\n')
  const size = count(value)
  const edit = (next: string) => {
    if (readOnly || next === display) return
    // 主编辑直接写入步骤，超限时整次撤回。弹窗有独立草稿，可原样保留到确认前修正。
    if (!draft && tooLong(next)) {
      setRejected(value)
      setReset((n) => n + 1)
      return
    }
    onChange(next)
    setRejected(undefined)
  }
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Hint>{L.note}</Hint>
        <Hint>
          {size} / {limit}
        </Hint>
      </div>
      {size > limit ? (
        <Notice type="error">{L.exceeded}</Notice>
      ) : (
        rejected === value && <Notice type="error">{L.rejected}</Notice>
      )}
      <CodeEditor
        key={reset}
        ariaLabel={msg.apps.components.sqlText}
        language="sql"
        readOnly={readOnly}
        value={display}
        onChange={edit}
      />
    </div>
  )
}
