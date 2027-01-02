import type { FoundationDeclaration, FoundationPlan } from '@/api/schema'
import { msg } from '@/i18n'
import { Button, Field, Hint, Notice, Segmented, Select } from '@/kit'
import { envHref } from '@/lib/env'
import { Link } from '@/lib/router'
import { problem, useFoundations } from '../../foundation/api'
import {
  InstanceFields,
  InstallationFields,
  useInstallation,
} from '../../foundation/InstallationFields'
import T from '../../foundation/messages.json'
import L from './messages.json'
import { newDeclaration } from './model'

type Props = {
  env: string
  value: FoundationDeclaration
  change: (d: FoundationDeclaration) => void
}

function Inputs({ env, value, change, plan }: Props & { plan: FoundationPlan }) {
  const install = value.action === 'install'
  const form = useInstallation(env, plan, install, value.host ?? '', value.parameters ?? {})
  const extra = Object.keys(form.values).filter((k) => !form.fields.some((f) => f.key === k))
  const unknownHost =
    !!value.host && form.hosts.isSuccess && !form.options.some((o) => o.value === value.host)
  return (
    <>
      <Hint>{install ? L.installHint : L.attachHint}</Hint>
      <InstanceFields
        form={form}
        name={value.instance}
        setName={(instance) => change({ ...value, instance })}
        choose={(host) => {
          const parameters = form.onHost(host)
          change({
            ...value,
            host,
            parameters: Object.keys(parameters).length ? parameters : undefined,
          })
        }}
      />
      {unknownHost && (
        <Notice type="warning">
          {value.host} · {T.noNode}
        </Notice>
      )}
      <InstallationFields
        form={form}
        setValues={(parameters) => change({ ...value, parameters })}
      />
      {!!extra.length && (
        <Notice type="warning">
          {L.keys} · {extra.join(msg.common.listSep)}{' '}
          <Button
            variant="link"
            onClick={() =>
              change({
                ...value,
                parameters: Object.fromEntries(
                  Object.entries(form.values).filter(([k]) => !extra.includes(k)),
                ),
              })
            }
          >
            {L.clear}
          </Button>
        </Notice>
      )}
    </>
  )
}

export function Editor({ env, value, change }: Props) {
  const query = useFoundations(env)
  if (query.error)
    return (
      <Notice type="error">
        {problem(query.error)}{' '}
        <Button variant="link" onClick={() => void query.refetch()}>
          {msg.common.retry}
        </Button>
      </Notice>
    )
  if (!query.data) return <Hint>{msg.common.loading}</Hint>
  const { plans, instances } = query.data
  const { action, instance, template, version } = value
  const plan = plans.find((p) => p.name === template && p.version === version)
  const available = instances.filter((i) => i.checkedAt && i.status === 'succeeded' && !i.reason)
  const current = available.find((i) => i.name === instance && plan?.id === i.planId)
  const prepare = (
    <Button variant="link" asChild>
      <Link to={envHref(env, 'apps/templates/software')}>{L.prepare}</Link>
    </Button>
  )
  return (
    <>
      <Field label={L.action}>
        <Segmented
          aria-label={L.action}
          value={action}
          options={[
            { value: 'install', label: T.install },
            { value: 'existing', label: T.existing },
            { value: 'reuse', label: L.reuse },
          ]}
          onChange={(next) => {
            if (next !== action)
              change(
                next === 'reuse' || action === 'reuse'
                  ? { ...newDeclaration(), action: next }
                  : { action: next, version, template, instance, host: value.host },
              )
          }}
        />
      </Field>
      {action === 'reuse' ? (
        <>
          <Field label={T.instances} required help={L.reuseHelp}>
            <Select
              aria-label={T.instances}
              searchable
              value={current?.id}
              emptyText={L.noInstance}
              options={available.map((i) => ({
                value: i.id,
                label: [i.name, i.software + ' ' + i.version, i.host].join(msg.common.titleSep),
              }))}
              onChange={(id) => {
                const i = available.find((v) => v.id === id)
                if (i)
                  change({ action, instance: i.name, template: i.software, version: i.version })
              }}
            />
          </Field>
          {(!available.length || (instance && !current)) && (
            <Notice type="warning">
              {instance && instance + msg.common.titleSep}
              {L.noInstance} {prepare}
            </Notice>
          )}
        </>
      ) : (
        <>
          <Field label={L.plan} required>
            <Select
              aria-label={L.plan}
              searchable
              value={plan?.id}
              emptyText={L.notReady}
              options={plans.map((p) => ({
                value: p.id,
                label: p.name + ' ' + p.version,
                disabled: !p.available,
                title: !p.available ? T.notAvailable : undefined,
              }))}
              onChange={(id) => {
                const p = plans.find((i) => i.id === id)
                if (p && p !== plan)
                  change({
                    template: p.name,
                    version: p.version,
                    action,
                    instance,
                    host: value.host,
                  })
              }}
            />
          </Field>
          {plan ? (
            <>
              {!plan.available && <Notice type="warning">{T.notAvailable}</Notice>}
              <Inputs {...{ env, value, change, plan }} />
            </>
          ) : (
            (!plans.length || template) && (
              <Notice type="warning">
                {template} {version} {L.notReady} {prepare}
              </Notice>
            )
          )}
        </>
      )}
    </>
  )
}
