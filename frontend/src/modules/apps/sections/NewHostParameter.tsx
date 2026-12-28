import type { TemplateParam } from '@/api/schema'
import { useRef, useState } from 'react'

import { msg } from '@/i18n'
import H from './hostParamMessages.json'
import { Field, FormModal, Hint, Input } from '@/kit'

const cols = msg.apps.editor.params.cols
const trim = (value: string) => value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '')

// 普通模板参数还要能被主机表达式完整引用。下标属于引用，不属于参数名。
function keyError(key: string, params: TemplateParam[]) {
  if (!key) return msg.common.fieldRequired(cols.key)
  if (Array.from(key).length > 128) return H.limit
  if (!/^\w+(?:\.\w+)?$/.test(key)) return H.invalid
  if (params.some((p) => trim(p.key) === key)) return H.duplicate
}

type Props = {
  params: TemplateParam[]
  replacing: boolean
  onCancel: () => void
  onCreate: (param: TemplateParam) => void
}

export function NewHostParameter({ params, replacing, onCancel, onCreate }: Props) {
  const [name, setName] = useState('')
  const [display, setDisplay] = useState('')
  const [tried, setTried] = useState(false)
  const nameInput = useRef<HTMLInputElement>(null)
  const labelInput = useRef<HTMLInputElement>(null)
  const key = trim(name)
  const label = trim(display)
  const invalidKey = keyError(key, params)
  const invalidLabel = Array.from(label).length > 128 ? H.limit : undefined
  const submit = () => {
    setTried(true)
    if (invalidKey) return nameInput.current?.focus()
    if (invalidLabel) return labelInput.current?.focus()
    onCreate({ key, type: 'host', required: true, ...(label ? { label } : {}) })
  }
  return (
    <FormModal open title={H.title} onClose={onCancel} onSubmit={submit} submitText={H.submit}>
      <div className="flex flex-col gap-3">
        <Hint>{H.hint}</Hint>
        <Field label={cols.key} required error={tried && invalidKey}>
          <Input
            ref={nameInput}
            autoFocus
            aria-label={cols.key}
            value={name}
            onChange={(e) => setName(e.target.value)}
            aria-invalid={!!(tried && invalidKey)}
          />
        </Field>
        <Field label={cols.label} error={tried && invalidLabel}>
          <Input
            ref={labelInput}
            aria-label={cols.label}
            value={display}
            onChange={(e) => setDisplay(e.target.value)}
            aria-invalid={!!(tried && invalidLabel)}
          />
        </Field>
        {replacing && <Hint>{H.replace}</Hint>}
      </div>
    </FormModal>
  )
}
