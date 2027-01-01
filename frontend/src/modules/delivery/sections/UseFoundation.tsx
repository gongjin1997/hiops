import { useState } from 'react'
import type { FoundationSuggestion } from '@/api/schema'
import { msg } from '@/i18n'
import { DescriptionList, Field, FormModal, Hint, NameLink, Select, Time } from '@/kit'
import { deploymentRecordHref } from '@/lib/executions/links'
import { usePermissions } from '@/lib/auth'
import { errorText, useAction } from '@/lib/query/action'
import { planInvalidations, saveSitePlan } from '../api'
import T from './foundationMessages.json'

type Props = {
  env: string
  product: string
  versionId: string
  projectId?: string
  options: FoundationSuggestion[]
  disabled: boolean
}

const scope = (s: FoundationSuggestion) => s.service || msg.delivery.params.tabs.environment
const identity = (s: FoundationSuggestion) => JSON.stringify([s.stackId, s.service ?? ''])

export function UseFoundation({
  env,
  product,
  versionId,
  projectId,
  options,
  disabled,
  close,
}: Props & { close: () => void }) {
  const perms = usePermissions(env)
  const [choice, select] = useState(options.length === 1 ? identity(options[0]!) : '')
  const selected = options.find((o) => identity(o) === choice)
  const save = useAction(
    (option: FoundationSuggestion) =>
      saveSitePlan(env, {
        product,
        versionId,
        projectId,
        foundation: { stackId: option.stackId, service: option.service },
      }),
    {
      invalidate: planInvalidations(env, product, projectId),
      success: msg.delivery.params.saved,
      onSuccess: close,
      errorToast: false,
    },
  )
  const label = (s: FoundationSuggestion) =>
    [s.name, s.software, scope(s)].join(msg.common.titleSep)
  return (
    <FormModal
      open
      onClose={close}
      title={T.title}
      submitText={T.approve}
      submitDisabled={!selected || disabled}
      submitting={save.isPending}
      error={choice && !selected ? T.missing : save.error ? errorText(save.error) : undefined}
      onSubmit={() => {
        if (selected && !disabled) save.mutate(selected)
      }}
    >
      <div className="flex flex-col gap-4">
        <Hint>{T.copy}</Hint>
        <Field label={T.instance} required>
          <Select
            aria-label={T.instance}
            searchable
            value={selected ? choice : undefined}
            placeholder={T.prompt}
            onChange={select}
            options={options.map((o) => ({ value: identity(o), label: label(o) }))}
          />
        </Field>
        {selected && (
          <DescriptionList
            columns={2}
            items={[
              { label: T.target, value: [product, scope(selected)].join(msg.common.titleSep) },
              { label: T.source, value: T[selected.source] },
              { label: T.planVersion, value: selected.version },
              {
                label: T.node,
                value: selected.host + (selected.localOnly ? msg.common.titleSep + T.local : ''),
              },
              {
                label: T.verified,
                value:
                  !perms.error && perms.has('deploy.record:read') ? (
                    <NameLink to={deploymentRecordHref(env, 'stack', selected.stackId)}>
                      <Time value={selected.checkedAt} />
                    </NameLink>
                  ) : (
                    <Time value={selected.checkedAt} />
                  ),
              },
              ...Object.entries(selected.values).map(([label, value]) => ({ label, value })),
            ]}
          />
        )}
      </div>
    </FormModal>
  )
}
