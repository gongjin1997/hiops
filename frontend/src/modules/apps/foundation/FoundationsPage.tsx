import { useState } from 'react'
import type {
  FoundationCatalog,
  FoundationInstance,
  FoundationPlan,
  FoundationPreset,
} from '@/api/schema'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  DataTable,
  DescriptionList,
  Digits,
  Hint,
  Modal,
  NameLink,
  Notice,
  Panel,
  RowActions,
  Segmented,
  Status,
  StatusDot,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { planningPath } from '@/lib/env/sections'
import { useSectionPanel } from '@/lib/env/useSectionPanel'
import { deploymentRecordHref } from '@/lib/executions/links'
import { isRunning, needsResolution } from '@/lib/executions/state'
import { localPage, useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { Link, useSearchParams } from '@/lib/router'
import { useIntent } from '../intent'
import { archive, refresh, useFoundations } from './api'
import { EnablePreset, NewPlan } from './Setup'
import { Launch, type Start } from './Launch'
import { Media } from './Media'
import T from './messages.json'

type Software = FoundationPlan | FoundationPreset
type Dialog =
  | { type: 'new' }
  | { type: 'setup'; preset: FoundationPreset }
  | { type: 'plan'; id: string }
  | { type: 'media'; id: string; proceed?: boolean }
  | { type: 'view'; id: string }
  | { type: 'start'; target: Start }
const sep = msg.common.titleSep
const scope = (item: { localOnly: boolean }) => (item.localOnly ? T.localOnly : T.shared)
const source = (item: FoundationInstance) => (item.source === 'install' ? T.new : T.existing)
const title = (s: Software) => s.name + ' ' + s.version
const id = (s: Software) => ('code' in s ? s.code : s.id)
const fields = (s: Software) => s.outputs.join(msg.common.listSep)

function catalog(data: FoundationCatalog): Software[] {
  const enabled = new Set(data.plans.map((p) => p.preset))
  return [...data.presets.filter((p) => !enabled.has(p.code)), ...data.plans]
}

function Adoptions({ item }: { item: FoundationInstance }) {
  return item.uses?.length ? (
    <div className="flex flex-col gap-2">
      <div className="font-medium">{T.copies}</div>
      <DescriptionList
        columns={1}
        items={item.uses.map((u) => ({
          label: [u.product, u.service || msg.delivery.params.tabs.environment].join(sep),
          value: u.keys.join(msg.common.listSep),
        }))}
      />
    </div>
  ) : null
}

function Details({
  item,
  close,
  planning,
}: {
  item: Software | FoundationInstance
  close: () => void
  /** 现场规划的地址；没有权限时不传 */
  planning?: string
}) {
  const instance = 'stackId' in item
  const items = instance
    ? [
        { label: T.plans, value: item.software + ' ' + item.version },
        { label: T.host, value: item.host },
        { label: T.source, value: source(item) },
        { label: T.lastTime, value: <Time value={item.checkedAt} /> },
        ...Object.entries(item.values).map(([label, value]) => ({ label, value })),
      ]
    : [
        { label: T.conditions, value: item.description },
        { label: T.publish, value: fields(item) },
        ...('id' in item
          ? [
              { label: T.accountInstall, value: item.installUser },
              { label: T.accountCheck, value: item.checkUser },
            ]
          : []),
      ]
  const note = instance ? item.reason : 'id' in item && !item.available ? T.notAvailable : undefined
  return (
    <Modal open onClose={close} title={instance ? item.name : title(item)} footer={null}>
      <div className="flex flex-col gap-4">
        {note && <Notice type="warning">{note}</Notice>}
        <DescriptionList
          columns={instance ? 2 : 1}
          items={[{ label: T.scope, value: scope(item) }, ...items]}
        />
        {instance && <Adoptions item={item} />}
        <Hint>{instance ? T.linked : T.preview}</Hint>
        {instance && planning && item.status === 'succeeded' && !item.reason && (
          <div className="flex justify-end">
            <Button asChild>
              <Link to={planning}>{T.adopt}</Link>
            </Button>
          </div>
        )}
      </div>
    </Modal>
  )
}

export function FoundationsPage() {
  const env = useRequiredEnvId()
  return <Foundations key={env} env={env} />
}

function Foundations({ env }: { env: string }) {
  const header = useSectionPanel(env, 'apps.templates', 'software')
  const [params, setParams] = useSearchParams()
  const instances = params.get('view') === 'instances'
  const show = (tab: string) => setParams(tab === 'instances' ? { view: tab } : {})
  const [dialog, setDialog] = useState<Dialog>()
  const close = () => setDialog(undefined)
  const query = useFoundations(env)
  const data = query.error ? undefined : query.data
  const plans = data && catalog(data)
  const items = data?.instances
  const byId = new Map(data?.plans.map((p) => [p.id, p]))
  const counts = new Map<string, number>()
  for (const item of items ?? []) counts.set(item.planId, (counts.get(item.planId) ?? 0) + 1)
  const perms = usePermissions(env)
  function saved(plan: FoundationPlan, proceed = false) {
    if (!plan.available) return close()
    if (plan.requiresMedia) return setDialog({ type: 'media', id: plan.id, proceed })
    if (proceed) return setDialog({ type: 'start', target: { action: 'install', plan } })
    close()
  }
  const readFiles = !perms.error && perms.has('ops.record:read')
  const write = !perms.error && perms.all('deploy.template:write', 'ops.record:read')
  const enable = write && perms.has('ops.script:write')
  const execute = !perms.error && perms.has('deploy.stack:execute')
  const record = !perms.error && perms.has('deploy.record:read')
  const planAccess = !perms.error && perms.has('delivery.param:read')
  const list = useListState()
  const q = list.q.trim().toLowerCase()
  const intent = useIntent()
  const confirm = useConfirm()
  const remove = useAction(
    (row: FoundationInstance | FoundationPlan) => {
      const instance = 'stackId' in row
      const ref = instance ? row.stackId : row.id
      return archive(env, instance ? 'instance' : 'plan', ref, intent.key(env, ref))
    },
    { success: T.archived, invalidate: refresh(env), errorToast: false, onSuccess: intent.reset },
  )
  const discard = (row: FoundationPlan | FoundationInstance, block: string) => ({
    key: 'archive',
    label: T.discard,
    danger: true,
    disabled: !!block,
    disabledReason: block,
    onClick: () =>
      void confirm({
        title: T.archiveTitle.replace('{name}', row.name),
        content:
          'stackId' in row ? (
            <div className="flex flex-col gap-3">
              <p>{T.archiveInstance}</p>
              <Adoptions item={row} />
            </div>
          ) : (
            T.archivePlan
          ),
        danger: true,
        okText: T.discard,
        onOk: () => remove.mutateAsync(row),
      }),
  })
  const planColumns: Column<Software>[] = [
    {
      key: 'name',
      title: T.name,
      sort: 'name',
      render: (_, r) => (
        <NameLink onClick={() => setDialog({ type: 'plan', id: id(r) })}>{r.name}</NameLink>
      ),
    },
    { key: 'version', title: T.version, width: 112, maxWidth: 180, render: (_, r) => r.version },
    {
      key: 'origin',
      title: T.catalog,
      width: 96,
      showFrom: 1130,
      render: (_, r) => ('code' in r || r.preset ? T.builtIn : T.added),
    },
    { key: 'scope', title: T.scope, width: 142, render: (_, r) => scope(r) },
    {
      key: 'params',
      title: T.publish,
      width: 180,
      maxWidth: 360,
      showFrom: 1350,
      render: (_, r) => fields(r),
    },
    {
      key: 'count',
      title: T.count,
      width: 92,
      align: 'right',
      render: (_, r) => <Digits>{counts.get(id(r)) ?? 0}</Digits>,
    },
    {
      key: 'status',
      title: T.status,
      width: 122,
      render: (_, r) =>
        'code' in r ? (
          <StatusDot tone="neutral">{T.pending}</StatusDot>
        ) : r.available && readFiles && r.requiresMedia && !r.media?.length ? (
          <StatusDot tone="warning">{T.mediaNone}</StatusDot>
        ) : (
          <StatusDot tone={r.available ? 'success' : 'warning'}>
            {r.available ? T.ready : T.disabled}
          </StatusDot>
        ),
    },
  ]
  if (write || execute)
    planColumns.push({
      key: 'ops',
      title: T.actions,
      width: plans?.some((p) => 'id' in p && p.requiresMedia) && write && execute ? 272 : 215,
      render: (_, r) =>
        'code' in r ? (
          <RowActions
            actions={[
              enable && {
                key: 'setup',
                label: T.setup,
                onClick: () => setDialog({ type: 'setup', preset: r }),
              },
            ]}
          />
        ) : (
          <RowActions
            max={4}
            actions={[
              ...(['install', 'existing'] as const).map(
                (action) =>
                  execute &&
                  !(action === 'install' && write && r.requiresMedia && !r.media?.length) && {
                    key: action,
                    label: T[action],
                    disabled:
                      !r.available ||
                      (action === 'install' && r.requiresMedia && (!readFiles || !r.media?.length)),
                    disabledReason: !r.available
                      ? T.notAvailable
                      : !readFiles
                        ? T.mediaNeedRead
                        : T.mediaMissing,
                    onClick: () => setDialog({ type: 'start', target: { plan: r, action } }),
                  },
              ),
              write &&
                r.requiresMedia && {
                  key: 'media',
                  label: T.media,
                  onClick: () => setDialog({ type: 'media', id: r.id }),
                  disabled: !r.available,
                  disabledReason: T.notAvailable,
                },
              write && discard(r, counts.has(r.id) ? T.hasInstances : ''),
            ]}
          />
        ),
    })
  const columns: Column<FoundationInstance>[] = [
    {
      key: 'name',
      title: T.instanceName,
      sort: 'name',
      render: (_, r) => (
        <NameLink onClick={() => setDialog({ type: 'view', id: r.id })}>{r.name}</NameLink>
      ),
    },
    {
      key: 'software',
      title: T.plans,
      width: 130,
      maxWidth: 270,
      render: (_, r) => r.software + ' ' + r.version,
    },
    { key: 'host', title: T.host, width: 124, maxWidth: 246, render: (_, r) => r.host },
    { key: 'source', title: T.source, width: 94, render: (_, r) => source(r) },
    {
      key: 'status',
      title: T.outcome,
      width: 99,
      render: (_, r) =>
        r.status !== 'succeeded' ? (
          <Status domain="execution" value={r.status} />
        ) : (
          <StatusDot tone={r.reason ? 'warning' : 'success'}>
            <span title={r.reason || undefined}>{r.reason ? T.disabled : T.checks}</span>
          </StatusDot>
        ),
    },
    {
      key: 'checkedAt',
      title: T.lastTime,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.checkedAt} />,
    },
  ]
  if (record || execute)
    columns.push({
      key: 'ops',
      title: T.actions,
      width: execute ? 200 : 116,
      render: (_, r) => {
        const plan = byId.get(r.planId)
        const busy = isRunning(r.status) || needsResolution(r.status)
        return (
          <RowActions
            actions={[
              record && {
                key: 'record',
                label: T.record,
                to: deploymentRecordHref(env, 'stack', r.stackId),
              },
              execute &&
                !!plan && {
                  key: 'recheck',
                  label: T.recheck,
                  disabled: busy || !plan.available,
                  disabledReason: busy ? T.busy : T.notAvailable,
                  onClick: () =>
                    setDialog({ type: 'start', target: { plan, action: 'recheck', instance: r } }),
                },
              execute && discard(r, busy ? T.busy : ''),
            ]}
          />
        )
      },
    })
  const toolbar = {
    lead: (
      <Segmented
        aria-label={T.software}
        value={instances ? 'instances' : 'plans'}
        onChange={show}
        options={[
          { value: 'plans', label: T.plans },
          { value: 'instances', label: T.instances },
        ]}
      />
    ),
    search: {
      value: list.q,
      onChange: list.setQ,
      placeholder: instances ? T.searchInstance : T.prompt,
    },
    filtered: list.filtered,
    onReset: list.reset,
    updatedAt: query.dataUpdatedAt,
    onRefresh: () => void query.refetch(),
    refreshing: query.isFetching,
    create: !instances && write && { label: T.custom, onClick: () => setDialog({ type: 'new' }) },
    actions: instances && planAccess && (
      <Button variant="outline" asChild>
        <Link to={envHref(env, planningPath)}>{T.goPlan}</Link>
      </Button>
    ),
  }
  const common = {
    query,
    toolbar,
    noMatch: list.filtered && { title: T.noMatch, onClear: list.reset },
  }
  const target = dialog?.type === 'start' ? dialog.target : undefined
  const mediaPlan = dialog?.type === 'media' && write ? byId.get(dialog.id) : undefined
  const detail =
    dialog?.type === 'view'
      ? items?.find((r) => r.id === dialog.id)
      : dialog?.type === 'plan'
        ? plans?.find((r) => id(r) === dialog.id)
        : undefined
  return (
    <>
      <Panel {...header} padding="none">
        {instances ? (
          <DataTable<FoundationInstance>
            {...common}
            variant="bare"
            id="apps.software.instances"
            ariaLabel={T.instances}
            columns={columns}
            rowKey={(r) => r.id}
            {...localPage(
              list,
              items?.filter((r) =>
                [
                  r.name,
                  r.host,
                  r.software,
                  r.version,
                  ...(r.uses ?? []).flatMap((u) => [u.product, u.service]),
                ]
                  .join(sep)
                  .toLowerCase()
                  .includes(q),
              ),
              { name: (r) => r.name },
            )}
            empty={{
              title: T.noInstances,
              description: T.emptyInstances,
              action: <Button onClick={() => show('plans')}>{T.start}</Button>,
            }}
          />
        ) : (
          <DataTable<Software>
            {...common}
            variant="bare"
            id="apps.software.plans"
            ariaLabel={T.plans}
            columns={planColumns}
            rowKey={id}
            {...localPage(
              list,
              plans?.filter((r) => title(r).toLowerCase().includes(q)),
              { name: (r) => r.name },
            )}
            empty={{ title: T.empty }}
          />
        )}
      </Panel>
      {dialog?.type === 'new' && write && <NewPlan env={env} saved={saved} close={close} />}
      {dialog?.type === 'setup' && enable && (
        <EnablePreset
          env={env}
          preset={dialog.preset}
          proceed={execute}
          saved={(plan) => saved(plan, execute)}
          close={close}
        />
      )}
      {mediaPlan && (
        <Media
          env={env}
          plan={mediaPlan}
          close={close}
          next={
            dialog?.type === 'media' && dialog.proceed && execute
              ? (preferredMedia, preferredHost, preferredImage) =>
                  setDialog({
                    type: 'start',
                    target: {
                      action: 'install',
                      plan: mediaPlan,
                      preferredHost,
                      preferredMedia,
                      preferredImage,
                    },
                  })
              : undefined
          }
        />
      )}
      {target && execute && (
        <Launch
          env={env}
          target={target}
          manageMedia={write}
          current={byId.get(target.plan.id)}
          changed={
            !byId.get(target.plan.id)?.available ||
            (target.action === 'recheck' &&
              !items?.some((r) => r.stackId === target.instance.stackId))
          }
          close={close}
          onStarted={() => {
            close()
            show('instances')
          }}
        />
      )}
      {detail && (
        <Details
          item={detail}
          close={close}
          planning={planAccess ? envHref(env, planningPath) : undefined}
        />
      )}
    </>
  )
}
