import { useState } from 'react'
import type { FoundationInstance, FoundationPlan, FoundationStart } from '@/api/schema'
import { InstanceFields, InstallationFields, useInstallation } from './InstallationFields'
import { Button, DescriptionList, FormDrawer, FormModal, Hint, Notice, useConfirm } from '@/kit'
import { productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { useIntent } from '../intent'
import { launch, refresh, problem, useReadiness } from './api'
import { Media, MediaFiles } from './Media'
import { platformLabel } from '@/domain/RepositoryFiles/platform'
import { forHost, hostPlatform, isImagePlan, type Platform } from './platform'
import T from './messages.json'

export type Start = {
  plan: FoundationPlan
  preferredHost?: string
  preferredMedia?: string
  preferredImage?: string
} & ({ action: 'install' | 'existing' } | { action: 'recheck'; instance: FoundationInstance })
type Props = {
  env: string
  target: Start
  manageMedia: boolean
  current?: FoundationPlan
  onStarted: () => void
  close: () => void
  changed: boolean
}

export function Launch({ env, target, current, manageMedia, onStarted, close, changed }: Props) {
  const { action, plan } = target
  const previous = target.action === 'recheck' ? target.instance : undefined
  const install = action === 'install'
  const [name, setName] = useState(previous?.name ?? '')
  const [host, setHost] = useState(previous?.host ?? target.preferredHost ?? '')
  const [values, setValues] = useState<Record<string, string>>(
    target.preferredImage ? { IMAGE_REF: target.preferredImage } : {},
  )
  const form = useInstallation(env, current ?? plan, install, host, values)
  const { params, index } = form
  const needMedia = install && plan.requiresMedia
  const platform = hostPlatform(index.get(host))
  const media = needMedia && current ? forHost(current, platform, params.IMAGE_REF) : undefined
  const [selected, setSelected] = useState(target.preferredMedia)
  const [supply, setSupply] = useState<Platform>()
  const choose = (value: string) => {
    setHost(value)
    const next = form.onHost(value)
    setValues(next)
    setSelected(
      needMedia && current
        ? forHost(current, hostPlatform(index.get(value)), next.IMAGE_REF)?.id
        : undefined,
    )
  }
  function changeValues(next: Record<string, string>) {
    setValues(next)
    if (form.selectImage && current) setSelected(forHost(current, platform, next.IMAGE_REF)?.id)
  }
  const picking = form.selectImage && !!form.images.length && !params.IMAGE_REF
  const mediaError = !platform
    ? T.mediaUnknown
    : !media
      ? T.mediaMissing
      : media.id !== selected
        ? T.mediaChanged
        : undefined
  const probe = !changed && (!needMedia || !mediaError) ? host : ''
  const node = useReadiness(env, plan.id, probe, action)
  const ready =
    !!probe && node.isSuccess && node.data.ready && !!name.trim() && (!!previous || form.ready)
  const verb = T[action]
  const title = (previous ? T.recheckTitle : install ? T.installTitle : T.existingTitle).replace(
    '{name}',
    previous?.name ?? plan.name + ' ' + plan.version,
  )
  const hint = previous
    ? T.recheckHint
    : install
      ? isImagePlan(plan)
        ? T.imageInstallHint
        : T.installHint
      : T.existingHint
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
  const canSupply = manageMedia && !changed && current && needMedia
  if (canSupply && supply)
    return (
      <Media
        env={env}
        plan={current}
        target={{ host, platform: supply }}
        close={() => setSupply(undefined)}
        next={(id, _, image) => {
          if (image) setValues({ ...values, IMAGE_REF: image })
          setSelected(id)
          setSupply(undefined)
        }}
      />
    )
  const Dialog = previous || form.fields.length + 2 <= 5 ? FormModal : FormDrawer
  return (
    <Dialog
      open
      title={title}
      width={isImagePlan(plan) ? 800 : undefined}
      onClose={close}
      onSubmit={() => void submit()}
      submitDisabled={!ready}
      submitting={act.isPending}
      error={changed ? T.old : problem(act.error)}
      submitText={verb}
      dirty={!previous && !!(name || host || Object.keys(values).length)}
    >
      <div className="flex flex-col gap-4">
        {install ? <Hint>{hint}</Hint> : <Notice>{hint}</Notice>}
        {plan.description && !isImagePlan(plan) && <Hint>{plan.description}</Hint>}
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
              {picking ? null : mediaError ? (
                <Notice
                  type="warning"
                  action={
                    canSupply &&
                    platform &&
                    !media && (
                      <Button variant="link" onClick={() => setSupply(platform)}>
                        {T.supply}
                      </Button>
                    )
                  }
                >
                  {mediaError}
                </Notice>
              ) : (
                media && <MediaFiles files={media.files} />
              )}
            </>
          ))}
        {probe &&
          (node.isPending ? (
            <Hint>{T.checkingNode}</Hint>
          ) : node.isError || !node.data.ready ? (
            <Notice
              type="warning"
              action={
                <Button
                  variant="link"
                  disabled={node.isFetching}
                  onClick={() => void node.refetch()}
                >
                  {T.checkNode}
                </Button>
              }
            >
              {node.isError ? (
                problem(node.error)
              ) : (
                <>
                  {node.data.reason} {T.waitingNode}
                </>
              )}
            </Notice>
          ) : null)}
        <InstallationFields form={form} locked={!!previous} setValues={changeValues} />
      </div>
    </Dialog>
  )
}
