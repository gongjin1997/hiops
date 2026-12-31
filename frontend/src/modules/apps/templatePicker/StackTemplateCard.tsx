import { useState } from 'react'
import { Button } from '@/kit'
import { formatTime } from '@/lib/format'
import type { DeployTemplate } from '../api'
import { VersionSelect, type VersionChoices } from '../versions/VersionControls'
import { TemplatePicker } from './TemplatePicker'
import type { TemplateChoice } from '../versions/requests'
import M from './messages.json'

export function StackTemplateCard({
  env,
  id,
  kind,
  version,
  template,
  versions,
  busy,
  loading,
  change,
}: {
  env: string
  id: string
  kind?: TemplateChoice['kind']
  version?: string
  template?: DeployTemplate
  versions: VersionChoices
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
              onChange={(value) =>
                change({
                  id,
                  version: value,
                  kind,
                  revision: kind
                    ? versions.data?.revision
                    : versions.data?.items.find((v) => v.version === value)?.revision,
                })
              }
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
          groups
          selected={{ id, kind }}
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
