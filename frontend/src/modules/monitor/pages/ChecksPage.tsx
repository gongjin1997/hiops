// 服务检查（页面设计「服务检查」，列表模式）：周期性 HTTP/TCP/进程/脚本检查列表、720 抽屉结构化表单（R1 无 JSON）、试运行与运行记录。
import { useMemo, useState } from 'react'
import T from '../incidentMessages.json'
import { hueOf } from '@/lib/kind'
import { useLocation } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { useNavigation } from '@/lib/auth'
import { normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useListState, localPage } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { labelOf, statusOf, statusOptions } from '@/lib/status'
import { monitorApi, monitorKeys, useChecks, type CheckDefinition } from '../api'
import { serviceHref } from '@/lib/env/product'
import { CheckDetail } from '../checks/CheckDetail'
import { checkSelection, indexChecks, useCheckLink } from '../checks/checkLink'
import { useNotificationBinding } from '@/domain/NotificationBinding/NotificationBinding'
import { CheckEditorPanel, mayEditChecks, useCheckEditor } from '../checks/CheckEditor'
import { CheckAccountField, CheckScriptField } from '../checks/ScriptCheckInputs'
import { initialCheck } from '../checks/definition'
import L from '../checks/messages.json'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  Form,
  FormSection,
  Input,
  Mono,
  NameLink,
  NumberInput,
  PageState,
  RowActions,
  Select,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
  toast,
  useConfirm,
} from '@/kit'

const M = msg.monitor
const C = M.checks
const CHECK_SWITCH_OPTIONS = statusOptions('switch')
/** 按结果筛选只分三种：失败、异常、超时都算不通过 */
const CHECK_VERDICT_OPTIONS = Object.entries(C.verdicts).map(([value, label]) => ({ value, label }))
const verdictGroup = (d: CheckDefinition) =>
  statusOf('checkVerdict', d.lastVerdict || 'pending').tone

function targetSummary(d: CheckDefinition, scriptNames?: Record<string, string>): string {
  const c = d.config ?? {}
  if (d.checkType === 'http' && c.url) return `${c.method || 'GET'} ${c.url || ''}`.trim()
  if (d.checkType === 'tcp' && c.host && c.port) return `${c.host || ''}:${c.port ?? ''}`
  if (d.checkType === 'process') return c.processName || c.processPattern || ''
  if (d.checkType === 'script' && c.scriptId) return scriptNames?.[c.scriptId] || L.scriptUnresolved
  return ''
}

export function ChecksPage() {
  const env = useRequiredEnvId()
  const nav = useNavigation(env)
  const { search } = useLocation()
  const canRead =
    !nav.error &&
    (nav.data?.environmentId === undefined || nav.data.environmentId === env) &&
    Array.isArray(nav.data?.permissions) &&
    nav.data.permissions.includes('observe.metric:read')
  const canWrite = canRead && mayEditChecks(env, nav.data)
  const canReadOps =
    !nav.error &&
    (nav.data?.environmentId === undefined || nav.data.environmentId === env) &&
    Array.isArray(nav.data?.permissions) &&
    nav.data.permissions.includes('ops.record:read')
  if (!canRead && checkSelection(search) !== null)
    return nav.isLoading ? null : <PageState kind="forbidden" />
  return (
    <EnvironmentChecks
      key={JSON.stringify([env, canWrite])}
      env={env}
      canWrite={canWrite}
      canRead={canRead}
      canReadOps={canReadOps}
    />
  )
}

function EnvironmentChecks({
  env,
  canWrite,
  canRead,
  canReadOps,
}: {
  env: string
  canWrite: boolean
  canRead: boolean
  canReadOps: boolean
}) {
  const { env: envObj } = useCurrentEnvironment()
  const isProd = normalizeEnvClass(envObj?.class) === 'production'
  const confirm = useConfirm()
  const list = useListState({ filterKeys: ['verdict', 'checkType', 'executor', 'status'] })
  const checks = useChecks(env)
  const scriptNames =
    canReadOps && !checks.error && !checks.isPlaceholderData ? checks.data?.scriptNames : undefined
  const [drawer, setDrawer] = useState<{ item?: CheckDefinition } | null>(null)
  const link = useCheckLink()
  const editable = canWrite && !link.open && !checks.error
  const nav = useNavigation(env)
  const catalog = canRead && !link.open && nav.data?.permissions.includes('delivery.project:read')
  // Resolve a link against the environment's full list, before filtering and pagination.
  const items = checks.error || checks.isPlaceholderData ? undefined : checks.data?.items
  const emptyList = Array.isArray(items) && !items.length && !list.filtered
  const { rows: definitions, byId } = useMemo(() => indexChecks(env, items), [env, items])

  const notifications = useNotificationBinding(
    env,
    'alert',
    canRead && !link.open,
    definitions,
    () => editable,
  )

  const rows = useMemo(() => {
    const q = list.q.toLowerCase()
    const ct = list.filters.checkType
    const ex = list.filters.executor
    const st = list.filters.status
    const vd = list.filters.verdict
    // 正在失败的在最前：打开这一页先要知道哪几项不通过
    const failing = (d: CheckDefinition) => d.status === 'active' && verdictGroup(d) === 'error'
    const matched = definitions.filter((d) => {
      if (vd && verdictGroup(d) !== vd) return false
      if (ct && d.checkType !== ct) return false
      if (ex && d.executor !== ex) return false
      if (st && d.status !== st) return false
      if (!q) return true
      return (
        d.name.toLowerCase().includes(q) || targetSummary(d, scriptNames).toLowerCase().includes(q)
      )
    })
    return matched.sort((a, b) => Number(failing(b)) - Number(failing(a)))
  }, [
    definitions,
    list.q,
    list.filters.verdict,
    list.filters.checkType,
    list.filters.executor,
    list.filters.status,
    scriptNames,
  ])

  const remove = useAction((id: string) => monitorApi.deleteCheck(env, id), {
    success: C.deleted,
    invalidate: [monitorKeys.checks(env)],
    errorToast: false,
  })
  const runNow = useAction((id: string) => monitorApi.runCheck(env, id), {
    invalidate: [
      monitorKeys.checks(env),
      [env, 'monitor', 'check-runs'],
      monitorKeys.incidents(env),
    ],
    onSuccess: (r) => void toast.success(C.runTriggered(r.summary)),
  })

  const columns: Column<CheckDefinition>[] = [
    {
      key: 'name',
      title: C.cols.name,
      render: (_, r) =>
        canRead ? (
          <NameLink to={link.href(r.id)}>{r.name}</NameLink>
        ) : (
          <span className="font-medium">{r.name}</span>
        ),
    },
    {
      key: 'type',
      title: C.cols.type,
      width: 88,
      render: (_, r) => (
        <Tag hue={hueOf('probe', r.checkType)}>
          {labelOf(C.types, r.checkType, 'monitor.checkType')}
        </Tag>
      ),
    },
    {
      key: 'executor',
      title: C.cols.executor,
      width: 92,
      showFrom: 1320,
      render: (_, r) => labelOf(C.executors, r.executor, 'monitor.executor'),
    },
    {
      key: 'target',
      title: C.cols.target,
      render: (_, r) => <Mono>{targetSummary(r, scriptNames) || msg.common.empty}</Mono>,
    },
    {
      key: 'period',
      title: C.cols.period,
      width: 96,
      showFrom: 1240,
      render: (_, r) => C.periodSec(r.periodSeconds),
    },
    {
      key: 'status',
      title: C.form.status,
      width: 96,
      render: (_, r) => <Status domain="switch" value={r.status} />,
    },
    {
      key: 'verdict',
      title: C.cols.verdict,
      width: 96,
      render: (_, r) => <Status domain="checkVerdict" value={r.lastVerdict || 'pending'} />,
    },
    {
      key: 'failures',
      title: C.cols.failures,
      width: 128,
      showFrom: 1120,
      render: (_, r) => <Mono>{C.failurePair(r.consecutiveFailures, r.alertAfterFailures)}</Mono>,
    },
    {
      key: 'lastRun',
      title: C.cols.lastRun,
      width: TIME_WIDTH,
      showFrom: 1080,
      render: (_, r) => <Time value={r.lastRunAt} />,
    },
    ...(editable || notifications.available
      ? [
          {
            key: 'ops',
            title: C.cols.actions,
            width: editable ? 144 : 100,
            render: (_: unknown, r: CheckDefinition) => (
              <RowActions
                actions={[
                  ...(editable
                    ? [{ key: 'run', label: C.runNow, onClick: () => runNow.mutate(r.id) }]
                    : []),
                  notifications.action(r.id),
                  ...(editable
                    ? [
                        {
                          key: 'edit',
                          label: M.common.edit,
                          onClick: () => setDrawer({ item: r }),
                        },
                        {
                          key: 'delete',
                          label: M.common.delete,
                          danger: true,
                          onClick: () =>
                            void confirm({
                              title: C.deleteTitle(r.name),
                              content: C.deleteBody,
                              okText: M.common.delete,
                              danger: true,
                              typeToConfirm: isProd ? r.name : undefined,
                              onOk: () => remove.mutateAsync(r.id),
                            }),
                        },
                      ]
                    : []),
                ]}
              />
            ),
          },
        ]
      : []),
  ]

  return (
    <>
      <DataTable<CheckDefinition>
        panel={{ 'aria-label': msg.shell.nav['monitor.checks'], ref: link.card, tabIndex: -1 }}
        id="monitor.checks"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: C.search },
          filters: [
            {
              key: 'verdict',
              label: C.cols.verdict,
              value: list.filters.verdict,
              onChange: (v) => list.setFilter('verdict', v),
              options: CHECK_VERDICT_OPTIONS,
            },
            {
              key: 'checkType',
              label: C.type,
              value: list.filters.checkType,
              onChange: (v) => list.setFilter('checkType', v),
              options: Object.entries(C.types).map(([value, label]) => ({ value, label })),
            },
            {
              key: 'executor',
              label: C.executor,
              value: list.filters.executor,
              onChange: (v) => list.setFilter('executor', v),
              options: Object.entries(C.executors).map(([value, label]) => ({ value, label })),
            },
            {
              key: 'status',
              label: C.form.status,
              value: list.filters.status,
              onChange: (v) => list.setFilter('status', v),
              options: CHECK_SWITCH_OPTIONS,
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: checks.dataUpdatedAt,
          onRefresh: () => {
            void checks.refetch()
            notifications.refresh()
          },
          refreshing: checks.isFetching,
          actions: (
            <>
              {catalog && (
                <NameLink to={serviceHref(env, undefined, 'checks')}>{T.delivery}</NameLink>
              )}
              {editable && !emptyList && (
                <Button onClick={() => setDrawer({})}>
                  <Plus aria-hidden />
                  {C.create}
                </Button>
              )}
            </>
          ),
        }}
        notice={notifications.feedback}
        columns={columns}
        rowKey={(r) => r.id}
        {...localPage(list, items ? rows : undefined)}
        query={link.open && checks.error ? { ...checks, error: null } : checks}
        empty={{
          title: C.emptyTitle,
          description: C.emptyDesc,
          action:
            editable && emptyList ? (
              <Button onClick={() => setDrawer({})}>{C.create}</Button>
            ) : undefined,
        }}
        noMatch={list.filtered && { title: C.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav['monitor.checks']}
      />
      {notifications.dialog}
      {editable && drawer && (
        <ConfirmProvider>
          <CheckDrawer
            env={env}
            item={drawer.item}
            scriptNames={scriptNames}
            canReadOps={canReadOps}
            onClose={() => setDrawer(null)}
          />
        </ConfirmProvider>
      )}
      {link.id !== null && (
        <CheckDetail
          key={link.id}
          env={env}
          id={link.id}
          row={byId.get(link.id)}
          checks={checks}
          onClose={link.close}
        />
      )}
    </>
  )
}

function CheckDrawer({
  env,
  item,
  scriptNames,
  canReadOps,
  onClose,
}: {
  env: string
  item?: CheckDefinition
  scriptNames?: Record<string, string>
  canReadOps: boolean
  onClose: () => void
}) {
  const { formProps, panel } = useCheckEditor({ env, item, onClose })
  const initial = initialCheck(item)
  const executor = Form.useWatch('executor', formProps.form) ?? initial.executor
  const checkType = Form.useWatch('checkType', formProps.form) ?? initial.checkType
  const pendingConfig =
    (Form.useWatch('status', formProps.form) ?? initial.status) === 'pending_config'
  const processPattern = Form.useWatch('processPattern', formProps.form) ?? initial.processPattern
  const needsProcess = !pendingConfig && !processPattern?.trim()

  return (
    <CheckEditorPanel {...panel}>
      <Form {...formProps} initialValues={initial}>
        <FormSection topic="basic">{C.form.secBasic}</FormSection>
        <div className="grid grid-cols-12 gap-x-6">
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item
              name="name"
              label={C.form.name}
              rules={[{ required: true, whitespace: true, message: C.form.nameRequired }]}
            >
              <Input maxLength={128} autoFocus={!item} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item name="status" label={C.form.status}>
              <Select options={CHECK_SWITCH_OPTIONS} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item name="checkType" label={C.form.checkType} rules={[{ required: true }]}>
              <Select
                options={Object.entries(C.types).map(([value, label]) => ({ value, label }))}
              />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item name="executor" label={C.form.executor}>
              <Select
                disabled={panel.pending || checkType === 'process' || checkType === 'script'}
                options={Object.entries(C.executors).map(([value, label]) => ({ value, label }))}
              />
            </Form.Item>
          </div>
        </div>

        <FormSection topic="target">{C.form.secTarget}</FormSection>
        {(executor === 'node' || checkType === 'process' || checkType === 'script') && (
          <Form.Item name="targetHosts" label={T.targetHosts} extra={T.targetHint}>
            <Select multiple creatable popup={false} separators={[',', T.inputSeparator]} />
          </Form.Item>
        )}

        {checkType === 'http' && (
          <>
            <div className="grid grid-cols-12 gap-x-6">
              <div className="col-span-12 min-w-0 lg:col-span-6">
                <Form.Item name="method" label={C.form.method}>
                  <Select options={['GET', 'HEAD', 'POST'].map((m) => ({ value: m, label: m }))} />
                </Form.Item>
              </div>
              <div className="col-span-12 min-w-0 lg:col-span-6">
                <Form.Item
                  name="url"
                  label={C.form.url}
                  rules={[
                    {
                      required: !pendingConfig,
                      whitespace: !pendingConfig,
                      message: C.form.urlRequired,
                    },
                  ]}
                >
                  <Input placeholder={C.form.urlPlaceholder} maxLength={512} spellCheck={false} />
                </Form.Item>
              </div>
              <div className="col-span-12 min-w-0 lg:col-span-6">
                <Form.Item
                  name="expectStatusMin"
                  label={C.form.expectMin}
                  validateTrigger="onBlur"
                  rules={[{ type: 'integer', min: 0, max: 599, message: L.httpRange }]}
                >
                  <NumberInput clampOnBlur={false} />
                </Form.Item>
              </div>
              <div className="col-span-12 min-w-0 lg:col-span-6">
                <Form.Item
                  name="expectStatusMax"
                  label={C.form.expectMax}
                  validateTrigger="onBlur"
                  rules={[{ type: 'integer', min: 0, max: 599, message: L.httpRange }]}
                >
                  <NumberInput clampOnBlur={false} />
                </Form.Item>
              </div>
            </div>
            <Form.Item name="expectBodyContains" label={C.form.expectBody}>
              <Input maxLength={256} spellCheck={false} />
            </Form.Item>
          </>
        )}

        {checkType === 'tcp' && (
          <div className="grid grid-cols-12 gap-x-6">
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item
                name="host"
                label={C.form.host}
                rules={[
                  {
                    required: !pendingConfig,
                    whitespace: !pendingConfig,
                    message: C.form.hostRequired,
                  },
                ]}
              >
                <Input placeholder={C.form.hostPlaceholder} maxLength={256} spellCheck={false} />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item
                name="port"
                label={C.form.port}
                validateTrigger="onBlur"
                rules={[
                  {
                    required: !pendingConfig,
                    type: 'integer',
                    min: pendingConfig ? 0 : 1,
                    max: 65535,
                    message: L.fields.port,
                  },
                ]}
              >
                <NumberInput clampOnBlur={false} />
              </Form.Item>
            </div>
          </div>
        )}

        {checkType === 'process' && (
          <div className="grid grid-cols-12 gap-x-6">
            <div className="col-span-12 min-w-0 lg:col-span-4">
              <Form.Item
                name="processName"
                label={C.form.processName}
                rules={[
                  {
                    required: needsProcess,
                    whitespace: needsProcess,
                    message: L.fields.processName,
                  },
                ]}
              >
                <Input maxLength={128} spellCheck={false} />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-4">
              <Form.Item name="processPattern" label={C.form.processPattern}>
                <Input maxLength={256} spellCheck={false} />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-4">
              <Form.Item
                name="minInstances"
                label={C.form.minInstances}
                validateTrigger="onBlur"
                rules={[{ type: 'integer', min: 0, max: 1000, message: L.fields.minInstances }]}
              >
                <NumberInput clampOnBlur={false} />
              </Form.Item>
            </div>
          </div>
        )}

        {checkType === 'script' && (
          <div className="grid grid-cols-12 gap-x-6">
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item
                name="scriptId"
                label={C.form.scriptId}
                rules={[
                  {
                    required: !pendingConfig,
                    whitespace: !pendingConfig,
                    message: L.fields.scriptId,
                  },
                ]}
              >
                <CheckScriptField
                  env={env}
                  scriptNames={scriptNames}
                  canReadOps={canReadOps}
                  disabled={panel.pending}
                />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item name="executeUser" label={C.form.executeUser}>
                <CheckAccountField env={env} canReadOps={canReadOps} disabled={panel.pending} />
              </Form.Item>
            </div>
          </div>
        )}

        <FormSection topic="schedule">{C.form.secRun}</FormSection>
        <div className="grid grid-cols-12 gap-x-6">
          <div className="col-span-12 min-w-0 lg:col-span-4">
            <Form.Item
              name="periodSeconds"
              label={C.form.periodSeconds}
              validateTrigger="onBlur"
              rules={[{ type: 'integer', min: 0, max: 86400, message: L.fields.periodSeconds }]}
            >
              <NumberInput clampOnBlur={false} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-4">
            <Form.Item
              name="timeoutSeconds"
              label={C.form.timeoutSeconds}
              validateTrigger="onBlur"
              rules={[{ type: 'integer', min: 0, max: 120, message: L.fields.timeoutSeconds }]}
            >
              <NumberInput clampOnBlur={false} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-4">
            <Form.Item
              name="alertAfterFailures"
              label={C.form.alertAfterFailures}
              validateTrigger="onBlur"
              rules={[{ type: 'integer', min: 0, max: 100, message: L.fields.alertAfterFailures }]}
            >
              <NumberInput clampOnBlur={false} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-4">
            <Form.Item
              name="attempts"
              label={C.form.attempts}
              validateTrigger="onBlur"
              rules={[{ type: 'integer', min: 0, max: 20, message: L.fields.attempts }]}
            >
              <NumberInput clampOnBlur={false} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-4">
            <Form.Item
              name="intervalSeconds"
              label={C.form.intervalSeconds}
              validateTrigger="onBlur"
              rules={[{ type: 'integer', min: 0, max: 300, message: L.fields.intervalSeconds }]}
            >
              <NumberInput clampOnBlur={false} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-4">
            <Form.Item
              name="passThresholdPercent"
              label={C.form.passThreshold}
              validateTrigger="onBlur"
              rules={[
                { type: 'integer', min: 0, max: 100, message: L.fields.passThresholdPercent },
              ]}
            >
              <NumberInput clampOnBlur={false} />
            </Form.Item>
          </div>
        </div>
      </Form>
    </CheckEditorPanel>
  )
}
