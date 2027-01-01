import { useState } from 'react'
import type { FoundationInstance, FoundationPlan, FoundationStart } from '@/api/schema'
import { MaintenanceNotice } from '@/domain/HostPicker/Maintenance'
import { indexHosts, maintainingHosts } from '@/domain/HostPicker/hosts'
import { msg } from '@/i18n'
import { DescriptionList, Field, FormModal, Hint, Input, Notice, Select, useConfirm } from '@/kit'
import { productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { useHosts } from '@/lib/query/hosts'
import { useIntent } from '../intent'
import { launch, refresh, problem } from './api'
import { MediaFiles, HostHint } from './Media'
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
  const fields = install ? plan.installInputs : plan.checkInputs
  const [name, setName] = useState(previous?.name ?? '')
  const [host, setHost] = useState(previous?.host ?? target.preferredHost ?? '')
  const [values, setValues] = useState<Record<string, string>>({})
  const params = Object.fromEntries(
    fields.map((f) => [f.key, values[f.key] ?? f.defaultValue ?? '']),
  )
  const portField = (key: string) => !!plan.preset && key.endsWith('_PORT')
  const invalidPort = (key: string) => {
    const value = params[key]
    return (
      portField(key) &&
      !!value &&
      (!/^[1-9]\d{3,4}$/.test(value) || Number(value) < 1024 || Number(value) > 65535)
    )
  }
  const hosts = useHosts(env)
  const index = indexHosts(hosts.data ?? [], 'hostName')
  const options = (hosts.data ?? [])
    .filter((h) => h.nodeId && !h.nodeDisabled && index.get(h.hostName)?.id === h.id)
    .map((h) => ({
      label: [h.hostName, h.address, h.nodeOnline ? '' : T.offline]
        .filter(Boolean)
        .join(msg.common.titleSep),
      value: h.hostName,
    }))
  const needMedia = install && plan.requiresMedia
  const platform = hostPlatform(index.get(host))
  const media = needMedia && current ? forHost(current, platform) : undefined
  const [selected, setSelected] = useState(target.preferredMedia)
  const choose = (value: string) => {
    setHost(value)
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
    !changed &&
    (!needMedia || !mediaError) &&
    !!name.trim() &&
    !!host &&
    (previous ||
      (hosts.isSuccess &&
        options.some((o) => o.value === host) &&
        fields.every((f) => !invalidPort(f.key) && (!f.required || !!params[f.key]?.trim()))))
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
          <div className="grid gap-4 md:grid-cols-2">
            <Field label={T.instanceName} required>
              <Input
                aria-label={T.instanceName}
                value={name}
                onChange={(e) => setName(e.target.value)}
                maxLength={80}
              />
            </Field>
            <Field
              label={T.host}
              required
              error={problem(hosts.error)}
              help={hosts.isSuccess && options.length === 0 ? <HostHint env={env} /> : undefined}
            >
              <Select
                aria-label={T.host}
                value={host || undefined}
                onChange={choose}
                searchable
                options={options}
                placeholder={T.hostPrompt}
                emptyText={T.noNode}
                loading={hosts.isLoading}
              />
            </Field>
          </div>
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
        <MaintenanceNotice names={maintainingHosts(index, [host])} />
        <DescriptionList
          columns={2}
          items={
            install && plan.installUser !== plan.checkUser
              ? [
                  { label: T.accountInstall, value: plan.installUser },
                  { label: T.accountCheck, value: plan.checkUser },
                ]
              : [{ label: T.account, value: plan.checkUser }]
          }
        />
        {!previous && fields.length > 0 && (
          <>
            <div className="grid gap-4 md:grid-cols-2">
              {fields.map((f) => {
                const label = f.label || f.key
                if (
                  plan.preset &&
                  plan.localOnly &&
                  f.key.endsWith('_HOST') &&
                  f.defaultValue === '127.0.0.1'
                )
                  return (
                    <Field key={f.key} label={label} help={f.description}>
                      <div className="py-2">{params[f.key]}</div>
                    </Field>
                  )
                const port = portField(f.key)
                return (
                  <Field
                    key={f.key}
                    label={label}
                    required={!!f.required}
                    help={f.description}
                    error={invalidPort(f.key) ? T.portError : undefined}
                  >
                    <Input
                      aria-label={label}
                      maxLength={port ? 5 : 2000}
                      inputMode={port ? 'numeric' : undefined}
                      value={params[f.key]}
                      onChange={(e) => setValues({ ...values, [f.key]: e.target.value })}
                    />
                  </Field>
                )
              })}
            </div>
            <Hint>{T.submitTip}</Hint>
          </>
        )}
      </div>
    </FormModal>
  )
}
