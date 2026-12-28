// 选一个脚本仓库里的已登记脚本，并能查看正文。部署步骤、堆栈命令和状态检查共用。
import type { ScriptRecord } from '@/api/schema'
import { useState } from 'react'

import { CodeViewer } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { errorText } from '@/lib/query/action'
import { useRegisteredScripts } from '../api'
import L from './messages.json'
import { Button, Drawer, Hint, Notice, Select } from '@/kit'

const usable = (script: ScriptRecord) => script.status === 'approved' && !script.digestMismatch

export function ScriptSelect({
  env,
  label,
  value,
  disabled,
  invalid,
  onSelect,
}: {
  env: string
  label: string
  value?: string
  disabled?: boolean
  invalid?: boolean
  onSelect: (script: ScriptRecord) => void
}) {
  const scripts = useRegisteredScripts(env)
  const [open, setOpen] = useState(false)
  const current = scripts.data?.find((script) => script.id === value)
  const choices = (scripts.data ?? []).filter((script) => usable(script) || script === current)
  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-center gap-2">
        <div className="min-w-0 flex-1">
          <Select
            aria-label={label}
            aria-invalid={invalid}
            disabled={disabled}
            searchable
            loading={scripts.isLoading}
            value={value || undefined}
            onSelect={(id) => {
              const script = choices.find((item) => item.id === id)
              if (script) onSelect(script)
            }}
            options={choices.map((script) => ({
              value: script.id,
              label: `${script.scriptName} (${script.type})${usable(script) ? '' : L.revoked}`,
              disabled: !usable(script),
            }))}
          />
        </div>
        {current && (
          <Button variant="outline" onClick={() => setOpen(true)}>
            {msg.common.view}
          </Button>
        )}
      </div>
      {scripts.isError && (
        <Notice
          type="warning"
          action={
            <Button variant="outline" size="sm" onClick={() => void scripts.refetch()}>
              {msg.common.retry}
            </Button>
          }
        >
          {errorText(scripts.error)}
        </Notice>
      )}
      {current && open && (
        <Drawer open title={L.title} size={720} onClose={() => setOpen(false)}>
          <div className="flex h-full flex-col gap-3 [overflow-wrap:anywhere]">
            <strong>{current.scriptName}</strong>
            <Hint>
              {L.digest} · {current.sha256}
            </Hint>
            <CodeViewer
              ariaLabel={L.title}
              language={current.type.startsWith('python') ? 'python' : 'shell'}
              value={current.content}
              minHeight={240}
              fill
            />
          </div>
        </Drawer>
      )}
    </div>
  )
}
