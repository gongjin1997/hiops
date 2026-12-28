import { useState } from 'react'
import { Button } from '@/kit'
import { formatTime } from '@/lib/format'
import type { DeployTemplate } from '../api'
import { VersionSelect } from '../versions/VersionControls'
import type { useVersions } from '../versions/requests'
import { TemplatePicker, type TemplateChoice } from './TemplatePicker'
import M from './messages.json'

export function StackTemplateCard({
  env,
  id,
  version,
  template,
  versions,
  busy,
  loading,
  change,
}: {
  env: string
  id: string
  version?: string
  template?: DeployTemplate
  versions: ReturnType<typeof useVersions>
  busy: boolean
  loading: boolean
  change: (choice: TemplateChoice) => void
}) {
  const [open, setOpen] = useState(false)
  const placeholder = !id ? M.empty : loading ? M.loading : M.unavailable
  return (
    <>
      <div className="flex min-h-8 flex-wrap items-center gap-3">
        <div className="min-w-0 flex-[1_1_14rem]">
          <div className="truncate font-semibold" title={template?.name}>
            {template?.name ?? placeholder}
          </div>
          {template && (
            <div className="text-13 text-muted-foreground [overflow-wrap:anywhere]">
              {template.steps.length} {M.steps} · {M.updated} {formatTime(template.updatedAt)}
            </div>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {id && (
            <VersionSelect
              list={versions}
              version={version}
              disabled={busy || versions.isFetching}
              onChange={(value) => change({ id, version: value })}
            />
          )}
          <Button
            variant="outline"
            disabled={busy}
            aria-label={id ? M.changeLabel : M.choose}
            onClick={() => setOpen(true)}
          >
            {id ? M.switch : M.choose}
          </Button>
        </div>
      </div>
      {open && !busy && (
        <TemplatePicker
          env={env}
          selected={{ id, version }}
          close={() => setOpen(false)}
          apply={(choice) => {
            setOpen(false)
            change(choice)
          }}
        />
      )}
    </>
  )
}
