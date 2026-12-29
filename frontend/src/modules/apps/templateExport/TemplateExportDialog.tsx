import { useState } from 'react'

import { msg } from '@/i18n'
import { errorText, useAction } from '@/lib/query/action'
import type { DeployTemplateListItem } from '@/api/schema'
import { downloadTemplate } from '../exportFile'
import { VersionSelect } from '../versions/VersionControls'
import { useVersions } from '../versions/requests'
import V from '../versions/messages.json'
import M from './templateExportMessages.json'
import { ErrorState, Field, Hint, Modal, Notice } from '@/kit'

const T = msg.apps.templates

export function TemplateExportDialog({
  env,
  template,
  onClose,
}: {
  env: string
  template: DeployTemplateListItem
  onClose: () => void
}) {
  const list = useVersions(env, template.id)
  const [version, setVersion] = useState(template.version)
  const row = list.data?.items.find((item) => item.version === version)
  const download = useAction(
    async () => {
      if (row) await downloadTemplate(env, { ...template, version, revision: row.revision })
    },
    { errorToast: false, onSuccess: onClose },
  )
  return (
    <Modal
      open
      title={M.title}
      width={520}
      okText={T.export}
      cancelText={msg.common.cancel}
      onClose={onClose}
      onOk={() => download.mutate()}
      busy={download.isPending}
      okDisabled={!row || list.isFetching}
    >
      <div className="flex flex-col gap-4">
        <Field label={T.cols.name}>{template.name}</Field>
        <Field label={V.title} required>
          <VersionSelect
            list={list}
            version={version}
            disabled={download.isPending || list.isFetching}
            onChange={(value) => {
              setVersion(value)
              download.reset()
            }}
          />
        </Field>
        <Hint>{M.scope}</Hint>
        {list.error && <ErrorState error={list.error} onRetry={() => void list.refetch()} />}
        {!!download.error && <Notice type="error">{errorText(download.error)}</Notice>}
      </div>
    </Modal>
  )
}
