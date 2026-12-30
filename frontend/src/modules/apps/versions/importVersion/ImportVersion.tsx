// 导入为新版本：读一份模板文件，用它的步骤、参数和说明在当前模板上建新版本。
import { useIntent } from '../../intent'
import type { DeployTemplateImportRequest } from '@/api/schema'
import { useState } from 'react'
import { useNavigate } from '@/lib/router'

import { Upload } from 'lucide-react'
import { errorText, useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { appsKeys, type DeployTemplate } from '../../api'
import { parseTemplateFile } from '../../exportFile'
import { createVersion, validVersion, versionHref, type useVersions } from '../requests'
import V from '../messages.json'
import L from './messages.json'
import { Button, Field, FileButton, FormModal, Hint, Input, Notice } from '@/kit'

type Props = {
  env: string
  record: DeployTemplate
  list: ReturnType<typeof useVersions>
  dirty: boolean
  disabled: boolean
  reload: () => void
}

export function ImportVersion(props: Props) {
  const [open, setOpen] = useState(false)
  const { dirty, disabled, list } = props
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Button
        variant="outline"
        disabled={disabled || dirty || !!list.error || list.isFetching}
        onClick={() => setOpen(true)}
      >
        <Upload />
        {L.title}
      </Button>
      {dirty && <Hint>{L.dirty}</Hint>}
      {open && <ImportDialog {...props} close={() => setOpen(false)} />}
    </div>
  )
}

function ImportDialog({ env, record, list, reload, close }: Props & { close: () => void }) {
  const navigate = useNavigate()
  const intent = useIntent()
  const [template, setTemplate] = useState<DeployTemplateImportRequest['template']>()
  const [version, setVersion] = useState('')
  const [problem, setProblem] = useState<string>()
  const { id, name, version: baseVersion, revision } = record

  const read = useAction((file: File) => parseTemplateFile(file), {
    errorToast: false,
    onSuccess: (data) => {
      setTemplate(data.template)
      setVersion(data.template.version ?? '')
    },
  })
  const save = useAction(
    async () => {
      const edit = {
        name,
        version,
        baseVersion,
        expectedRevision: revision,
        steps: template?.steps ?? [],
        parameters: template?.parameters ?? [],
        description: template?.description ?? '',
      }
      return createVersion(env, id, edit, intent.key(env, id, edit))
    },
    {
      errorToast: false,
      success: L.success,
      invalidate: [appsKeys.templates(env), appsKeys.template(env, id)],
      onSuccess: () => navigate(versionHref(env, id, version), { replace: true }),
    },
  )
  const pick = (file?: File) => {
    if (!file || read.isPending || save.isPending) return
    setTemplate(undefined)
    setVersion('')
    setProblem(undefined)
    save.reset()
    read.mutate(file)
  }
  const submit = () => {
    if (read.isPending || save.isPending) return
    const issue = !template
      ? L.required
      : !validVersion(version)
        ? V.invalid
        : list.data?.items.some((v) => v.version === version)
          ? V.duplicate
          : undefined
    setProblem(issue)
    if (!issue) save.mutate()
  }
  const failed = save.error ?? read.error
  const error = problem ?? (failed ? errorText(failed) : undefined)
  // 当前版本被别人改过：重读之后才能再导入
  const conflict = !problem && isApiError(save.error) && save.error.status === 409

  return (
    <FormModal
      open
      title={L.title}
      onClose={close}
      dirty={!!template}
      submitting={save.isPending}
      submitText={L.submit}
      onSubmit={submit}
    >
      <div className="flex flex-col gap-3">
        <Notice>{L.info}</Notice>
        <div className="flex flex-wrap items-center gap-2">
          {L.target} <strong>{name}</strong>
          {L.from} <strong>{baseVersion}</strong>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <FileButton
            inputLabel={L.file}
            accept=".json,application/json"
            disabled={save.isPending}
            loading={read.isPending}
            onPick={pick}
          >
            {template ? L.change : L.pick}
          </FileButton>
          {template && (
            <Hint>
              {L.summary
                .replace('{steps}', String(template.steps.length))
                .replace('{params}', String(template.parameters?.length ?? 0))}
            </Hint>
          )}
        </div>
        <Field label={V.branchName} htmlFor="import-version" required>
          <Input
            id="import-version"
            value={version}
            disabled={!template || save.isPending}
            onChange={(e) => {
              setVersion(e.target.value)
              setProblem(undefined)
              if (save.isError) save.reset()
            }}
          />
        </Field>
        {error && (
          <Notice
            type="error"
            action={
              conflict && (
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => {
                    close()
                    reload()
                  }}
                >
                  {L.reload}
                </Button>
              )
            }
          >
            {error}
          </Notice>
        )}
      </div>
    </FormModal>
  )
}
