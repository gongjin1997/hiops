// 部署模板编辑页的“堆栈运维”页签：这个版本的运维命令和状态检查。
import type { TemplateParam } from '@/api/schema'
import { useEffect, useRef } from 'react'

import { Plus } from 'lucide-react'
import { errorText } from '@/lib/query/action'
import { CheckFields } from './CheckFields'
import { CommandFields } from './CommandFields'
import type { OpsDraft } from './useOpsDraft'
import L from './messages.json'
import { Button, ErrorState, FormLock, Hint, Loading, Notice, SectionTitle } from '@/kit'

export function OpsEditor({
  env,
  ops,
  params,
  locked,
}: {
  env: string
  ops: OpsDraft
  /** 这个版本已保存的模板参数，命令的参数值可以引用 */
  params: TemplateParam[]
  locked: boolean
}) {
  const box = useRef<HTMLDivElement>(null)
  const { query, issues, pending } = ops
  const failed = !pending && issues.length > 0
  useEffect(() => {
    if (!failed) return
    const field = box.current?.querySelector(`[aria-invalid="true"]:not(:disabled)`)
    if (!(field instanceof HTMLElement)) return
    field.scrollIntoView?.({ block: 'center' })
    field.focus({ preventScroll: true })
  }, [failed])
  if (query.error) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  if (!query.data) return <Loading />
  return (
    <FormLock locked={pending}>
      <div ref={box} className="flex flex-col gap-4">
        {ops.conflict ? (
          <Notice type="warning">{L.conflict}</Notice>
        ) : (
          <Notice>{L.separate}</Notice>
        )}
        {issues.length > 0 && (
          <Notice type="error">
            {issues.find((e) => !e.field.includes('['))?.message ??
              L.invalid.replace('{n}', String(issues.length))}
          </Notice>
        )}
        {!ops.conflict && !!ops.error && <Notice type="error">{errorText(ops.error)}</Notice>}
        <SectionTitle>{L.commands}</SectionTitle>
        {!ops.commands.length && <Hint>{L.noCommands}</Hint>}
        {ops.commands.map((command, i) => (
          <CommandFields
            key={i}
            env={env}
            index={i}
            command={command}
            params={params}
            locked={locked}
            errorOf={ops.errorOf}
            onChange={(patch) => ops.changeCommand(i, patch)}
            onRemove={() => ops.removeCommand(i)}
          />
        ))}
        {!locked && (
          <Button variant="dashed" className="w-full" onClick={ops.addCommand}>
            <Plus />
            {L.addCommand}
          </Button>
        )}
        <SectionTitle>{L.checks}</SectionTitle>
        {!ops.statusChecks.length && <Hint>{L.noChecks}</Hint>}
        {ops.statusChecks.map((check, i) => (
          <CheckFields
            key={i}
            env={env}
            index={i}
            check={check}
            locked={locked}
            errorOf={ops.errorOf}
            onChange={(patch) => ops.changeCheck(i, patch)}
            onRemove={() => ops.removeCheck(i)}
          />
        ))}
        {!locked && (
          <Button variant="dashed" className="w-full" onClick={ops.addCheck}>
            <Plus />
            {L.addCheck}
          </Button>
        )}
      </div>
    </FormLock>
  )
}
