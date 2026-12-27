import { useQuery } from '@tanstack/react-query'

import { msg } from '@/i18n'
import type { FlowTemplateRow, ReleaseInput, ScheduleRecord } from '../api'
import type { Session } from '../flowProjects/lookup'
import { inputs, message, sources, validRelease } from './catalog'
import { effective, fields, formats, receipt, type Binding } from './model'
import { ownerLabel } from '../catalog/ownership'
import { MAX_RELEASE_NODES } from '../nodeLimit'
import { maintenanceNames, MaintenanceNotice } from '@/domain/HostPicker/Maintenance'
import L from './messages.json'
import { Button, Checkbox, Field, Hint, Input, Notice, NumberInput, Select } from '@/kit'

const labels = [L.binary, 'Elasticsearch', L.generic]
const fresh = { staleTime: 0, gcTime: 0, retry: false, refetchOnWindowFocus: false }
const R = msg.release.releases

type Props = {
  session: Session
  value: ReleaseInput
  busy: boolean
  change: (r: ReleaseInput) => void
  override?: { binding: Binding; set: (patch: Binding) => void }
  fieldErrors?: Record<string, string>
  groupError?: string
  bindingStep?: string
}

export function DeployFields({
  session,
  value,
  busy,
  change,
  override,
  fieldErrors,
  groupError,
  bindingStep,
}: Props) {
  const { env, key, deploy } = session
  const merged = { ...value, ...override?.binding }
  const release = { ...merged, nodeIds: Array.isArray(merged.nodeIds) ? merged.nodeIds : [] }
  const base = useQuery({
    ...fresh,
    queryKey: [env, 'release', 'fixed', key],
    enabled: deploy,
    queryFn: ({ signal }) => sources(env, signal),
  })
  const target = value.environment
  const app = value.application
  const known =
    !base.error &&
    base.data?.targets.some((t) => t.id === target) &&
    base.data.apps.some((a) => a.id === app)
  const catalog = useQuery({
    ...fresh,
    queryKey: [env, 'release', 'fixed', key, target, app],
    enabled: deploy && !!target && !!known,
    queryFn: ({ signal }) => inputs(env, target, signal, app),
  })
  if (!deploy) return <Notice type="warning">{L.denied}</Notice>
  const baseData = !base.error && !base.isFetching ? base.data : undefined
  const items = known && !catalog.error && !catalog.isFetching ? catalog.data : undefined
  const err = base.error || (known && catalog.error)
  const update = (patch: Partial<ReleaseInput>) => change({ ...value, ...patch })
  const mutate = (patch: Binding) =>
    override ? override.set({ ...override.binding, ...patch }) : update(patch)
  const options = (rows: { id: string; name: string }[] = []) =>
    rows.map((r) => ({ value: r.id, label: r.name === r.id ? r.id : r.name + ' · ' + r.id }))
  const toggle = (field: (typeof fields)[number]) => {
    if (!override) return
    const next = { ...override.binding }
    if (Object.hasOwn(next, field)) delete next[field]
    else if (field === 'nodeIds') next.nodeIds = [...release.nodeIds]
    else next[field] = value[field]
    override.set(next)
  }
  const inherited = (field: (typeof fields)[number]) =>
    !!override && !Object.hasOwn(override.binding, field)
  const label = (field: (typeof fields)[number]) =>
    override ? (
      <div className="flex flex-wrap items-center gap-2">
        <span>{L[field]}</span>
        <Checkbox
          aria-label={L.override + L[field]}
          disabled={busy}
          checked={!inherited(field)}
          onChange={() => toggle(field)}
        >
          {L.override}
        </Checkbox>
      </div>
    ) : (
      L[field]
    )
  const blocked = busy || !baseData
  const selected = items?.history.find((r) => r.versionId === release.configVersionId)
  const fe = (name: string) => fieldErrors?.[name]
  return (
    <div className="flex flex-col gap-4" data-binding-step={bindingStep}>
      {groupError && <Notice type="error">{groupError}</Notice>}
      {err && <Notice type="error">{message(err)}</Notice>}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Hint>
          {override
            ? value.application + ' · ' + value.environment + ' · ' + value.name
            : L.chooseTarget}
        </Hint>
        <Button
          variant="outline"
          disabled={busy || base.isFetching || catalog.isFetching}
          onClick={() => {
            void base.refetch()
            if (known) void catalog.refetch()
          }}
        >
          {msg.common.refresh}
        </Button>
      </div>
      {!override && (
        <>
          <Field label={L.name} data-field="name" error={fe('name')}>
            <Input
              aria-label={L.name}
              maxLength={160}
              value={value.name}
              placeholder={msg.release.releases.nameHint}
              disabled={busy}
              aria-invalid={!!fe('name')}
              onChange={(e) => update({ name: e.target.value })}
            />
          </Field>
          <div className="grid grid-cols-12 gap-x-6 gap-y-5">
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Field required label={L.app} data-field="application" error={fe('application')}>
                <Select
                  aria-label={L.app}
                  disabled={blocked}
                  value={value.application || undefined}
                  searchable
                  aria-invalid={!!fe('application')}
                  onChange={(application) => {
                    const previous = items?.history.find(
                      (r) => r.versionId === value.configVersionId,
                    )
                    update({
                      application,
                      configVersionId: previous && !previous.application ? previous.versionId : '',
                    })
                  }}
                  options={options(baseData?.apps)}
                />
              </Field>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Field required label={L.target} data-field="environment" error={fe('environment')}>
                <Select
                  aria-label={L.target}
                  disabled={blocked}
                  value={target || undefined}
                  searchable
                  aria-invalid={!!fe('environment')}
                  options={options(baseData?.targets)}
                  onChange={(environment) =>
                    update({ environment, nodeIds: [], configVersionId: '' })
                  }
                />
              </Field>
            </div>
          </div>
        </>
      )}
      <div className="grid grid-cols-12 gap-x-6 gap-y-5">
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <Field
            label={label('artifactId')}
            required={!override}
            data-field="artifactId"
            error={fe('artifactId')}
          >
            <Select
              aria-label={L.artifactId}
              disabled={blocked || inherited('artifactId')}
              searchable
              aria-invalid={!!fe('artifactId')}
              options={(baseData?.artifacts ?? []).map((a) => ({
                value: a.id,
                label: [a.name, a.version, a.id].join(' · '),
              }))}
              value={release.artifactId || undefined}
              onChange={(artifactId) => mutate({ artifactId })}
            />
          </Field>
        </div>
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <Field
            label={label('configVersionId')}
            help={override ? undefined : msg.release.releases.configHint}
            data-field="configVersionId"
            error={fe('configVersionId')}
          >
            <Select
              aria-label={L.configVersionId}
              clearable
              disabled={blocked || !items || inherited('configVersionId')}
              searchable
              aria-invalid={!!fe('configVersionId')}
              loading={catalog.isFetching}
              options={(items?.history ?? []).map((c) => ({
                value: c.versionId,
                label: [c.name, 'v' + c.version, c.versionId, ownerLabel(c)].join(' · '),
              }))}
              value={selected?.versionId}
              onChange={(configVersionId) => mutate({ configVersionId: configVersionId ?? '' })}
            />
          </Field>
        </div>
      </div>
      <Field
        label={label('nodeIds')}
        required={!override}
        help={L.nodes}
        data-field="nodeIds"
        error={fe('nodeIds')}
      >
        <Select
          aria-label={L.nodeIds}
          disabled={blocked || !items || inherited('nodeIds')}
          searchable
          aria-invalid={!!fe('nodeIds')}
          multiple
          maxTags={5}
          max={MAX_RELEASE_NODES}
          options={options(
            items?.nodes.map((n) =>
              n.maintenance ? { ...n, name: msg.release.releases.maintenanceLabel(n.name) } : n,
            ),
          )}
          loading={catalog.isFetching}
          value={release.nodeIds}
          onChange={(ids) => mutate({ nodeIds: ids.map(String) })}
        />
      </Field>
      <MaintenanceNotice names={maintenanceNames(items?.nodes, release.nodeIds)} />
      {items && (!items.history.length || !items.nodes.length) ? (
        <Notice type="warning">{L.empty}</Notice>
      ) : baseData &&
        target &&
        app &&
        (!known ||
          (items &&
            release.artifactId &&
            release.nodeIds.length > 0 &&
            !validRelease(release, baseData, items))) ? (
        <Notice type="warning">{L.invalid}</Notice>
      ) : null}
      {!override && (
        <div className="grid grid-cols-12 gap-x-6 gap-y-5">
          <div className="col-span-12 min-w-0 lg:col-span-4">
            <Field label={L.format} data-field="packageFormat" error={fe('packageFormat')}>
              <Select
                aria-label={L.format}
                clearable
                placeholder={L.auto}
                value={value.packageFormat || undefined}
                disabled={busy}
                aria-invalid={!!fe('packageFormat')}
                options={formats.map((v, i) => ({ value: v, label: labels[i] }))}
                onChange={(packageFormat) => update({ packageFormat })}
              />
            </Field>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-4">
            <Field
              label={R.maxDownloads}
              data-field="maxConcurrentDownloads"
              error={fe('maxConcurrentDownloads')}
            >
              <NumberInput
                aria-label={L.downloads}
                min={0}
                precision={0}
                disabled={busy}
                aria-invalid={!!fe('maxConcurrentDownloads')}
                value={value.maxConcurrentDownloads}
                onChange={(n) => update({ maxConcurrentDownloads: n ?? undefined })}
              />
            </Field>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-4">
            <Field
              label={R.maxInstalls}
              data-field="maxConcurrentInstalls"
              error={fe('maxConcurrentInstalls')}
            >
              <NumberInput
                aria-label={L.installs}
                min={0}
                precision={0}
                disabled={busy}
                aria-invalid={!!fe('maxConcurrentInstalls')}
                value={value.maxConcurrentInstalls}
                onChange={(n) => update({ maxConcurrentInstalls: n ?? undefined })}
              />
            </Field>
          </div>
        </div>
      )}
    </div>
  )
}

export function EffectiveBindings({
  template,
  row,
  detail,
}: {
  template?: FlowTemplateRow
  row: ScheduleRecord
  detail?: ScheduleRecord
}) {
  if (
    !detail ||
    !template ||
    !receipt(row.projectId, row, detail, row.id) ||
    template.id !== detail.templateId ||
    template.revision !== detail.revision
  )
    return <Notice type="warning">{L.unreadable}</Notice>
  let values
  try {
    values = effective(template, detail.bindings)
  } catch {
    return <Notice type="warning">{L.unreadable}</Notice>
  }
  return values.length ? (
    <div className="flex flex-col gap-2">
      <strong>{L.effective}</strong>
      {values.map(({ key, release }) => (
        <div key={key}>
          <strong>
            {key} · {release.application} · {release.environment}
          </strong>
          {fields.map((field) => (
            <div key={field}>
              {L[field]} ·{' '}
              {Object.hasOwn(detail.bindings[key] ?? {}, field) ? L.override : L.inherit}
              {' · '}
              {field === 'nodeIds'
                ? release.nodeIds.join(msg.common.listSep)
                : release[field] || msg.common.empty}
            </div>
          ))}
        </div>
      ))}
    </div>
  ) : null
}
