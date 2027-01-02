import { useState } from 'react'
import type { FoundationInstance, FoundationPlan, FoundationStart } from '@/api/schema'
import { InstanceFields, InstallationFields, useInstallation } from './InstallationFields'
import { DescriptionList, FormModal, Hint, Notice, useConfirm } from '@/kit'
import { productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { useIntent } from '../intent'
import { launch, refresh, problem } from './api'
import { MediaFiles } from './Media'
import { platformLabel } from '@/domain/RepositoryFiles/platform'
import { forHost, hostPlatform } from './platform'
import T from './messages.json'

export type Start = { plan: FoundationPlan; preferredHost?: string; preferredMedia?: string } & (
  { action: 'install' | 'existing' } | { action: 'recheck'; instance: FoundationInstance }
)
type Props = {
  env: string
  target: Start
  current?: FoundationPlan
  onStarted: () => void
  close: () => void
  changed: boolean
}

export function Launch({ env, target, current, onStarted, close, changed }: Props) {
  const { action, plan } = target
  const previous = target.action === 'recheck' ? target.instance : undefined
  const install = action === 'install'
  const [name, setName] = useState(previous?.name ?? '')
  const [host, setHost] = useState(previous?.host ?? target.preferredHost ?? '')
  const [values, setValues] = useState<Record<string, string>>({})
  const form = useInstallation(env, plan, install, host, values)
  const { params, index } = form
  const needMedia = install && plan.requiresMedia
  const platform = hostPlatform(index.get(host))
  const media = needMedia && current ? forHost(current, platform) : undefined
  const [selected, setSelected] = useState(target.preferredMedia)
  const choose = (value: string) => {
    setHost(value)
    setValues(form.onHost(value))
    setSelected(
      needMedia && current ? forHost(current, hostPlatform(index.get(value)))?.id : undefined,
    )
  }
  const mediaError = !platform
    ? T.mediaUnknown
    : !media
      ? T.mediaMissing
      : media.id !== selected
        ? T.mediaChanged
        : undefined
  const ready =
    !changed && (!needMedia || !mediaError) && !!name.trim() && !!host && (previous || form.ready)
  const verb = T[action]
  const title = (previous ? T.recheckTitle : install ? T.installTitle : T.existingTitle).replace(
    '{name}',
    previous?.name ?? plan.name + ' ' + plan.version,
  )
  const hint = previous ? T.recheckHint : install ? T.installHint : T.existingHint
  const prod = productionConfirmMeta(useCurrentEnvironment().env, env)
  const confirm = useConfirm()
  const intent = useIntent()
  const act = useAction((body: FoundationStart) => launch(env, body, intent.key(env, body)), {
    invalidate: refresh(env),
    errorToast: false,
    onSuccess: onStarted,
  })
  const submit = async () => {
    if (!ready || act.isPending) return
    if (
      prod.isProd &&
      !(await confirm({ title, content: hint, okText: verb, ...prod.confirmProps }))
    )
      return
    act.mutate({
      planId: plan.id,
      mediaId: media?.id,
      action,
      confirmEnvironment: prod.confirmEnvironment,
      ...(previous
        ? { previousStackId: previous.stackId }
        : { name: name.trim(), host, parameters: params }),
    })
  }
  return (
    <FormModal
      open
      width={previous ? 520 : 800}
      title={title}
      onClose={close}
      onSubmit={() => void submit()}
      submitDisabled={!ready}
      submitting={act.isPending}
      error={changed ? T.old : problem(act.error)}
      submitText={verb}
      dirty={!previous && !!(name || host || Object.keys(values).length)}
    >
      <div className="flex flex-col gap-4">
        {/* 安装是他自己点的，只写一句说明；接入和重新检查有要先确认的事 */}
        {install ? <Hint>{hint}</Hint> : <Notice>{hint}</Notice>}
        {plan.description && <Hint>{plan.description}</Hint>}
        {previous ? (
          <DescriptionList
            columns={2}
            items={[
              { label: T.host, value: host },
              ...Object.entries(previous.values).map(([label, value]) => ({ label, value })),
            ]}
          />
        ) : (
          <InstanceFields form={form} name={name} setName={setName} choose={choose} />
        )}
        {needMedia &&
          (!host ? (
            <Hint>{T.mediaAuto}</Hint>
          ) : (
            <>
              {platform && (
                <DescriptionList
                  columns={1}
                  items={[{ label: T.mediaScope, value: platformLabel(platform) }]}
                />
              )}
              {mediaError ? (
                <Notice type="warning">{mediaError}</Notice>
              ) : (
                media && <MediaFiles files={media.files} />
              )}
            </>
          ))}
        <InstallationFields form={form} locked={!!previous} setValues={setValues} />
      </div>
    </FormModal>
  )
}
