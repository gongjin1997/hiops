import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { validChoice, type RepositoryChoice } from '@/domain/RepositoryFiles/candidates'
import { msg } from '@/i18n'
import {
  fieldError,
  replaceFile,
  repositoryDigest,
  repositoryId,
  text,
  type Config,
  type Issue,
} from '../stepInputs'
import { RepositoryPicker } from '../softwareFiles/RepositoryPicker'
import { currentRepositoryScope, useRepositoryScope } from '../softwareFiles/scope'
import W from '../softwareFiles/messages.json'
import M from '../stepMessages.json'
import { Button, Field, FormModal, Hint, Notice } from '@/kit'

const C = msg.apps.components
type Props = {
  env: string
  config: Config
  readOnly?: boolean
  update: (config: Config) => void
  issues: Issue[]
}

/** 文件分发的来源：从软件仓库选一个文件，步骤里只存编号和摘要。 */
export function FileSource(props: Props) {
  const scope = useRepositoryScope(props.env)
  return <Editor key={JSON.stringify([scope, props.readOnly])} {...props} scope={scope} />
}

function Editor({ env, config, readOnly, update, issues, scope }: Props & { scope?: string }) {
  const client = useQueryClient()
  const [draft, setDraft] = useState<{ choice?: RepositoryChoice; tried?: boolean }>()
  const saved = { id: text(config[repositoryId]), sha256: text(config[repositoryDigest]) }
  const inline = 'content' in config
  const chosen = validChoice(saved)
  const close = () => setDraft(undefined)
  const replace = () => {
    if (!scope || currentRepositoryScope(client, env) !== scope) return
    if (!validChoice(draft?.choice)) {
      setDraft({ tried: true })
      return
    }
    update(replaceFile(config, draft.choice))
    close()
  }
  return (
    <div data-field="file-source">
      <Field label={W.title} required error={fieldError(issues, 'file-source')}>
        {chosen ? (
          <div className="flex flex-col gap-1 [overflow-wrap:anywhere]">
            <span>{saved.id}</span>
            <Hint>{saved.sha256}</Hint>
          </div>
        ) : (
          <div>{inline ? C.inline : M.missingSource}</div>
        )}
        {!readOnly &&
          (scope ? (
            <div>
              <Button variant="outline" size="sm" onClick={() => setDraft({})}>
                {chosen || inline ? C.replaceFile : W.choose}
              </Button>
            </div>
          ) : (
            <Hint>{W.denied}</Hint>
          ))}
        {draft && scope && (
          <FormModal
            open
            title={chosen || inline ? C.replaceFile : W.choose}
            onClose={close}
            onSubmit={replace}
            submitText={chosen || inline ? C.replace : msg.common.ok}
            error={draft.tried && !draft.choice ? W.pick : undefined}
          >
            <div className="flex flex-col gap-3">
              {(chosen || inline) && <Notice type="warning">{W.replace}</Notice>}
              <RepositoryPicker
                env={env}
                scope={scope}
                chosen={draft.choice}
                onChange={(choice) => setDraft({ choice })}
              />
            </div>
          </FormModal>
        )}
      </Field>
    </div>
  )
}
