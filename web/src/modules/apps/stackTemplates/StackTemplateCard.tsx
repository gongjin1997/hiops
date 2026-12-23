import { useState } from 'react'
import { Button } from '@/kit'
import { formatTime } from '@/lib/format'
import type { DeployTemplate } from '../api'
import { VersionSelect } from '../versions/VersionControls'
import { hasRevision, type useVersions } from '../versions/requests'
import { StackTemplateDrawer } from './StackTemplateDrawer'
import type { StackChoice } from './requests'
import M from './messages.json'

type Props = {
  env: string
  id: string
  version?: string
  template?: DeployTemplate
  versions: ReturnType<typeof useVersions>
  manual: boolean
  busy: boolean
  loading: boolean
  change: (choice: StackChoice) => void
}

export function StackTemplateCard({
  env,
  id,
  version,
  template,
  versions,
  manual,
  busy,
  loading,
  change,
}: Props) {
  const [open, setOpen] = useState(false)
  const placeholder = !id
    ? M.empty
    : loading
      ? M.verify
      : manual && !version
        ? M.manual
        : M.unavailable
  const selectVersion = (value: string) => {
    const row = versions.data?.items.find((v) => v.version === value)
    if (row && hasRevision(row.revision)) change({ id, version: value, revision: row.revision })
  }

  return (
    <>
      <div className="flex min-h-8 flex-wrap items-center gap-3">
        <div className="min-w-0 flex-[1_1_14rem]">
          <div className="truncate font-semibold" title={template?.name}>
            {template?.name ?? placeholder}
          </div>
          {template && (
            <div className="text-13 text-muted-foreground [overflow-wrap:anywhere]">
              {M.ordinary} · {template.steps.length} {M.steps} · {M.updated}{' '}
              {template.updatedAt ? formatTime(template.updatedAt) : M.unknown}
            </div>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {id && (
            <VersionSelect
              list={versions}
              version={version}
              disabled={busy || versions.isFetching}
              onChange={selectVersion}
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
        <StackTemplateDrawer
          bound={versions}
          env={env}
          id={id}
          version={version}
          manual={manual}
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
