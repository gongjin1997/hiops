// 选一个脚本仓库里的已登记脚本，并能查看正文。部署步骤、堆栈命令和状态检查共用。
import type { ScriptSummary } from '@/api/schema'

import { ScriptPreview } from '@/domain/Scripts/ScriptContent'
import { msg } from '@/i18n'
import { errorText } from '@/lib/query/action'
import { useRegisteredScripts } from '@/domain/Scripts/registry'
import L from './messages.json'
import { Button, Notice, Select } from '@/kit'

const usable = (script: ScriptSummary) => script.status === 'approved' && !script.digestMismatch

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
