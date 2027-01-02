import type { FoundationPlan } from '@/api/schema'
import { MaintenanceNotice } from '@/domain/HostPicker/Maintenance'
import { indexHosts, maintainingHosts } from '@/domain/HostPicker/hosts'
import { msg } from '@/i18n'
import { DescriptionList, Field, Hint, Input, Select } from '@/kit'
import { useHosts } from '@/lib/query/hosts'
import { problem } from './api'
import { HostHint } from './Media'
import { hostPlatform, imageTag, isImagePlan, variants } from './platform'
import T from './messages.json'

type Values = Record<string, string>

export function useInstallation(
  env: string,
  plan: FoundationPlan,
  install: boolean,
  host: string,
  values: Values,
) {
  const fields = install ? plan.installInputs : plan.checkInputs
  const hosts = useHosts(env)
  const index = indexHosts(hosts.data ?? [], 'hostName')
  const control = !!plan.preset && fields.some((f) => f.key === 'KUBE_HOST')
  const address = (name: string) => {
    const value = index.get(name)?.address ?? ''
    return /^(?:\d{1,3}\.){3}\d{1,3}$/.test(value) ? value : ''
  }
  const selectImage = install && isImagePlan(plan)
  const imagesFor = (name: string) =>
    selectImage
      ? variants(plan, hostPlatform(index.get(name))).flatMap((m) =>
          m.imageRef ? [m.imageRef] : [],
        )
      : []
  const images = imagesFor(host)
  const onHost = (name: string) => {
    if (control) return { ...values, KUBE_HOST: address(name) }
    if (!selectImage) return values
    const previous = values.IMAGE_REF
    const matching = imagesFor(name).filter(
      (ref) => !previous || imageTag(previous) === imageTag(ref),
    )
    return { ...values, IMAGE_REF: matching.length === 1 ? matching[0] : '' }
  }
  const params = Object.fromEntries(
    fields.map((f) => [
      f.key,
      values[f.key] ?? (control && f.key === 'KUBE_HOST' ? address(host) : (f.defaultValue ?? '')),
    ]),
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
  const options = (hosts.data ?? [])
    .filter((h) => h.nodeId && !h.nodeDisabled && index.get(h.hostName)?.id === h.id)
    .map((h) => ({
      label: [h.hostName, h.address, h.nodeOnline ? '' : T.offline]
        .filter(Boolean)
        .join(msg.common.titleSep),
      value: h.hostName,
    }))

  const ready =
    hosts.isSuccess &&
    options.some((o) => o.value === host) &&
    (!selectImage || images.includes(params.IMAGE_REF)) &&
    fields.every((f) => !invalidPort(f.key) && (!f.required || !!params[f.key]?.trim()))
  return {
    env,
    plan,
    install,
    host,
    values,
    onHost,
    selectImage,
    images,
    fields,
    params,
    portField,
    invalidPort,
    hosts,
    index,
    options,
    ready,
  }
}

type Installation = ReturnType<typeof useInstallation>

export function InstanceFields({
  form,
  name,
  setName,
  choose,
}: {
  form: Installation
  name: string
  setName: (v: string) => void
  choose: (v: string) => void
}) {
  const { env, host, hosts, options } = form
  return (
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
  )
}

export function InstallationFields({
  form,
  locked,
  setValues,
}: {
  form: Installation
  locked?: boolean
  setValues: (v: Values) => void
}) {
  const { host, index, plan, install, fields, values, params, portField, invalidPort } = form
  return (
    <>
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
      {!locked && fields.length > 0 && (
        <>
          <div className={fields.length === 1 ? 'grid gap-4' : 'grid gap-4 md:grid-cols-2'}>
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
              if (form.selectImage && f.key === 'IMAGE_REF') {
                const ref = params[f.key]
                return (
                  <Field
                    key={f.key}
                    label={label}
                    required
                    help={ref ? <span className="break-all">{ref}</span> : T.imageChoose}
                  >
                    <Select
                      aria-label={label}
                      searchable
                      value={ref || undefined}
                      disabled={!host || !form.images.length}
                      emptyText={T.mediaMissing}
                      options={form.images.map((image) => ({
                        label: imageTag(image),
                        value: image,
                      }))}
                      onChange={(v) => setValues({ ...values, IMAGE_REF: v ?? '' })}
                    />
                  </Field>
                )
              }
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
    </>
  )
}
