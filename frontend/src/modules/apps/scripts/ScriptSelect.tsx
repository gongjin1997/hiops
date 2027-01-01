import { useState } from 'react'
import { ScriptEditor } from '@/domain/Scripts/ScriptEditor'
import type { ScriptSummary } from '@/api/schema'

import { ScriptPreview } from '@/domain/Scripts/ScriptContent'
import { msg } from '@/i18n'
import { errorText } from '@/lib/query/action'
import { useRegisteredScripts, useScriptRegistration } from '@/domain/Scripts/registry'
import L from './messages.json'
import { Button, Notice, Select } from '@/kit'

const usable = (script: ScriptSummary) => script.status === 'approved' && !script.digestMismatch

// 环境准备、部署步骤、堆栈命令和状态检查共用选择与登记。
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
  onSelect: (script: ScriptSummary) => void
}) {
  const scripts = useRegisteredScripts(env)
  const registration = useScriptRegistration(env)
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
        {!disabled && registration && (
          <NewScript key={registration} env={env} label={label} onSelect={onSelect} />
        )}
        {current && <ScriptPreview key={current.id} env={env} script={current} title={L.title} />}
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
    </div>
  )
}

// 切换环境、账号或失去写权限时卸载整个草稿，权限恢复后不会再次打开。
function NewScript({
  env,
  label,
  onSelect,
}: {
  env: string
  label: string
  onSelect: (script: ScriptSummary) => void
}) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button
        size="sm"
        variant="link"
        aria-label={L.add.replace('{label}', label)}
        onClick={() => setOpen(true)}
      >
        {msg.ops.scripts.add}
      </Button>
      {open && <ScriptEditor env={env} close={() => setOpen(false)} onSaved={onSelect} />}
    </>
  )
}
