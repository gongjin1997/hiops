// 接口列表（页面设计「接口列表」，主从模式）：左栏按上游服务分组，右栏为接口规则表格；新建/编辑用 720 宽抽屉，全表单无 JSON 编辑（R1）。
import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { isApiError } from '@/lib/request/errors'
import { Link, useSearchParams } from '@/lib/router'
import { labels, hasTag, tagInput, trimTag, validTag } from '../tags/value'
import { preserveGrants, useRuleWrite } from '../tags/save'
import T from '../tags/messages.json'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { useMe, useNavigation } from '@/lib/auth'
import { BatchTable } from '../batch/BatchTable'
import { readRules, session, useRuleList, type Session } from '../batch/session'
import L from '../batch/messages.json'
import { envHref, normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { ParameterFields } from './ParameterFields'
import { queryTags, ruleParameters } from '../gatewayFields'
import M from '../gatewayMessages.json'
import { useGatewaySave } from '../useGatewaySave'
import {
  gatewayApi,
  gatewayKeys,
  useGatewayApps,
  useGatewayRouters,
  useGatewayUpstreams,
  type GatewayParameter,
  type GatewayRule,
  type GatewayRuleInput,
} from '../api'
import {
  Button,
  type Column,
  ForbiddenState,
  Form,
  FormDrawer,
  FormSection,
  Input,
  Mono,
  NameLink,
  Notice,
  NumberInput,
  PageLoading,
  RowActions,
  Select,
  SideList,
  SplitPanel,
  StatusDot,
  Switch,
  Tag,
  Textarea,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const A = msg.api
const R = A.rules
const METHODS = ['GET', 'POST', 'PUT', 'DELETE', 'PATCH', 'HEAD'] as const
const ALL_GROUP = '__all__'
const UNGROUPED = '__none__'

export function ApiListPage() {
  const env = useRequiredEnvId()
  const me = useMe(),
    nav = useNavigation(env)
  const access = session(env, me.data, nav.data)
  if (me.isFetching || nav.isFetching) return <PageLoading />
  if (!access || me.error || nav.error) return <ForbiddenState description={L.revoked} />
  return <Rules key={access.key} access={access} />
}

function Rules({ access }: { access: Session }) {
  const { env, write: canWrite } = access
  const [revoked, revoke] = useState(false)
  const { env: envObj } = useCurrentEnvironment()
  const isProd = normalizeEnvClass(envObj?.class) === 'production'
  const confirm = useConfirm()
  const list = useListState({ filterKeys: ['method', 'group', 'appId', 'tag'] })
  const rules = useRuleList(access)
  const upstreams = useGatewayUpstreams(env)
  const [drawer, setDrawer] = useState<{ rule?: GatewayRule } | null>(null)

  const all = useMemo(
    () => (rules.error ? [] : (rules.data?.items ?? [])),
    [rules.data, rules.error],
  )
  const [params] = useSearchParams()
  const tags = useMemo(() => [...new Set(all.flatMap((row) => labels(row.tags)))].sort(), [all])
  const filters = {
    tag: list.filters.tag,
    appId: list.filters.appId,
    method: list.filters.method,
    q: list.q,
  }
  const valid = params.getAll('tag').length === 1 && validTag(filters.tag)
  const badTag = params.has('tag') && !valid
  const filterKey = JSON.stringify(filters)
  const filtered = useQuery<Awaited<ReturnType<typeof readRules>>>({
    queryKey: [env, 'gateway', 'tagged', access.key, filterKey, rules.dataUpdatedAt],
    // 更新全量列表后重查当前标签。只衔接同一会话、同一筛选的两次读取。
    placeholderData: (previous, last) =>
      last?.queryKey[3] === access.key && last.queryKey[4] === filterKey ? previous : undefined,
    queryFn: ({ signal }) => readRules(access, signal, filters),
    enabled: valid && rules.isSuccess && !rules.isFetching,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })
  const query = valid && rules.isSuccess ? filtered : rules
  const refreshing = rules.isFetching || query.isFetching
  const apps = [...new Set(all.map((row) => row.appId).filter((id): id is string => !!id))].sort()
  const upstreamMap = useMemo(() => {
    const m = new Map<string, string>()
    for (const u of upstreams.data?.items ?? []) m.set(u.alias, u.name || u.alias)
    return m
  }, [upstreams.data])

  const selectedGroup = list.filters.group || ALL_GROUP

  const groupEntries = useMemo(() => {
    const counts = new Map<string, number>()
    for (const r of all) {
      const k = r.upstreamAlias || r.service || UNGROUPED
      counts.set(k, (counts.get(k) ?? 0) + 1)
    }
    return [...counts.entries()].sort(([a], [b]) => a.localeCompare(b))
  }, [all])

  const rows = useMemo(() => {
    const q = list.q.toLowerCase()
    const m = list.filters.method
    if (badTag || rules.error || (filtered.error && list.filters.tag)) return []
    const visible = list.filters.tag ? (filtered.data?.items ?? []) : all
    return visible.filter((r) => {
      const grp = r.upstreamAlias || r.service || UNGROUPED
      if (selectedGroup !== ALL_GROUP && grp !== selectedGroup) return false
      if (list.filters.appId && r.appId !== list.filters.appId) return false
      if (m && r.method.toUpperCase() !== m) return false
      if (list.filters.tag) return hasTag(r.tags, trimTag(list.filters.tag))
      if (!q) return true
      return (
        r.name.toLowerCase().includes(q) ||
        (r.path ?? '').toLowerCase().includes(q) ||
        (r.routerUrl ?? '').toLowerCase().includes(q) ||
        (r.upstreamAlias ?? r.service ?? '').toLowerCase().includes(q)
      )
    })
  }, [all, selectedGroup, list.filters, list.q, badTag, rules.error, filtered.error, filtered.data])
  const page = Math.min(list.page, Math.max(1, Math.ceil(rows.length / list.pageSize)))
  const paged = rows.slice((page - 1) * list.pageSize, page * list.pageSize)

  const remove = useAction((id: string) => gatewayApi.deleteRule(env, id), {
    success: R.deleted,
    invalidate: [gatewayKeys.rules(env)],
    errorToast: false,
  })

  const columns: Column<GatewayRule>[] = [
    {
      key: 'name',
      title: R.cols.name,
      width: 168,
      render: (_, r) => (
        <NameLink to={envHref(env, `api/apis/${encodeURIComponent(r.id)}/overview`)}>
          {r.name}
        </NameLink>
      ),
    },
    {
      key: 'app',
      title: R.form.app,
      width: 116,
      defaultHidden: true,
      render: (_, r) => <Mono>{r.appId || msg.common.empty}</Mono>,
    },
    {
      key: 'tags',
      title: T.tags,
      width: 140,
      defaultHidden: true,
      render: (_, r) =>
        r.tags?.length ? (
          <span title={r.tags.join(msg.common.listSep)}>{r.tags.join(msg.common.listSep)}</span>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'method',
      title: R.cols.method,
      width: 80,
      render: (_, r) => (
        <Tag>
          <Mono>{r.method}</Mono>
        </Tag>
      ),
    },
    {
      key: 'path',
      title: R.cols.path,
      width: 180,
      render: (_, r) => (
        <Mono>
          {(r.path || r.targetUrl?.replace(/^https?:\/\/[^/]+/i, ''))?.split(/[?#]/)[0] ||
            msg.common.empty}
        </Mono>
      ),
    },
    {
      key: 'upstream',
      title: R.cols.upstream,
      width: 140,
      defaultHidden: true,
      render: (_, r) => {
        const alias = r.upstreamAlias || r.service
        return alias ? (upstreamMap.get(alias) ?? alias) : r.routerUrl || msg.common.empty
      },
    },
    {
      key: 'limit',
      title: R.cols.limit,
      width: 112,
      defaultHidden: true,
      render: (_, r) =>
        r.isLimit ? (
          R.limitText(r.perMinute)
        ) : (
          <span className="text-muted-foreground">{R.limitOff}</span>
        ),
    },
    {
      key: 'auth',
      title: R.cols.auth,
      width: 96,
      defaultHidden: true,
      render: (_, r) => (r.needAuthorize ? <Tag>{R.authRequired}</Tag> : <Tag>{R.authOpen}</Tag>),
    },
    {
      key: 'status',
      title: R.cols.status,
      width: 88,
      render: (_, r) => (
        <StatusDot tone={r.enabled ? 'success' : 'neutral'}>
          {r.enabled ? A.common.enabled : A.common.disabled}
        </StatusDot>
      ),
    },
    {
      key: 'updatedAt',
      title: R.cols.updatedAt,
      width: TIME_WIDTH,
      defaultHidden: true,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    ...(canWrite
      ? [
          {
            key: 'ops',
            title: R.cols.actions,
            width: 120,
            render: (_: unknown, r: GatewayRule) => (
              <RowActions
                actions={[
                  {
                    key: 'edit',
                    label: A.common.edit,
                    disabled: refreshing,
                    disabledReason: msg.common.loading,
                    onClick: () => setDrawer({ rule: r }),
                  },
                  {
                    key: 'delete',
                    label: A.common.delete,
                    disabled: refreshing,
                    disabledReason: msg.common.loading,
                    danger: true,
                    onClick: () =>
                      void confirm({
                        title: R.deleteTitle(r.name),
                        content: R.deleteBody,
                        okText: A.common.delete,
                        danger: true,
                        typeToConfirm: isProd ? r.name : undefined,
                        onOk: () => remove.mutateAsync(r.id),
                      }),
                  },
                ]}
              />
            ),
          },
        ]
      : []),
  ]

  if (
    revoked ||
    [rules.error, filtered.error].some(
      (error) => isApiError(error) && [401, 403, 404].includes(error.status),
    )
  )
    return <ForbiddenState description={L.revoked} />
  return (
    <>
      <SplitPanel
        side={
          <SideList
            label={R.groupsLabel}
            groups={[
              {
                label: R.groupsLabel,
                items: [
                  { key: ALL_GROUP, label: R.allGroups, count: all.length },
                  ...groupEntries.map(([key, count]) => ({
                    key,
                    label: key === UNGROUPED ? R.ungrouped : (upstreamMap.get(key) ?? key),
                    count,
                  })),
                ],
              },
            ]}
            selected={selectedGroup}
            onSelect={(k) => list.setFilter('group', k === ALL_GROUP ? undefined : k)}
          />
        }
      >
        <BatchTable
          toolbar={{
            search: { value: list.q, width: 220, onChange: list.setQ, placeholder: R.search },
            filters: [
              {
                key: 'appId',
                label: R.form.app,
                value: list.filters.appId,
                onChange: (v) => list.setFilter('appId', v),
                options: apps.map((id) => ({ value: id, label: id })),
              },
              {
                key: 'method',
                label: R.method,
                value: list.filters.method,
                onChange: (v) => list.setFilter('method', v),
                options: METHODS.map((value) => ({ value, label: value })),
              },
              {
                key: 'tag',
                label: T.tags,
                value: list.filters.tag,
                searchable: true,
                onChange: (v) => list.setFilter('tag', v),
                options: tags.map((value) => ({ value, label: value })),
              },
            ],
            filtered: list.filtered || badTag,
            onReset: list.reset,
            onRefresh: () => void rules.refetch(),
            refreshing,
            actions: canWrite && (
              <Button onClick={() => setDrawer({})}>
                <Plus aria-hidden />
                {R.create}
              </Button>
            ),
          }}
          id="api.rules"
          variant="bare"
          selectionKey={JSON.stringify([list.q, list.filters, badTag, query.errorUpdatedAt])}
          access={access}
          revoke={() => revoke(true)}
          matches={rows}
          columns={columns}
          rowKey={(r) => r.id}
          data={query.data && !query.error ? paged : undefined}
          query={{
            isLoading: query.isLoading,
            isFetching: refreshing,
            error: query.error,
            refetch: query.refetch,
          }}
          total={rows.length}
          page={page}
          pageSize={list.pageSize}
          onPageChange={(p, ps) => list.setPage(p, ps)}
          empty={{
            title: R.emptyTitle,
            description: R.emptyDesc,
            action: canWrite ? (
              <Button onClick={() => setDrawer({})}>{R.create}</Button>
            ) : undefined,
          }}
          noMatch={
            (list.filtered || badTag) && {
              title: badTag ? T.badFilter : R.noMatch,
              onClear: list.reset,
            }
          }
          ariaLabel={msg.shell.nav['api.apis']}
        />
      </SplitPanel>
      {canWrite && drawer && (
        <RuleDrawer
          key={drawer.rule?.id}
          access={access}
          revoke={() => revoke(true)}
          rule={drawer.rule}
          onClose={() => setDrawer(null)}
        />
      )}
    </>
  )
}

interface RuleFormValues {
  name: string
  appId?: string
  service?: string
  routerId?: string
  method: string
  path?: string
  enabled: boolean
  description?: string
  tags?: string[]
  queryKeys?: string[]
  strictQueryKeys: boolean
  parameters?: GatewayParameter[]
  isLimit: boolean
  perMinute: number
  perHour: number
  perDay: number
  needAuthorize: boolean
}

function RuleDrawer({
  access,
  rule,
  onClose,
  revoke,
}: {
  access: Session
  rule?: GatewayRule
  onClose: () => void
  revoke: () => void
}) {
  const env = access.env
  const { write, uncertain } = useRuleWrite(access, revoke, rule)
  const [form] = Form.useForm<RuleFormValues>()
  const upstreams = useGatewayUpstreams(env)
  const routers = useGatewayRouters(env)
  const apps = useGatewayApps(env, access.apps)
  const isLimit = Form.useWatch('isLimit', form)
  const editing = !!rule

  const save = useGatewaySave(
    form,
    (v: RuleFormValues) => {
      const body: GatewayRuleInput = {
        ...preserveGrants(rule),
        ...tagInput(rule?.tags, v.tags),
        name: v.name.trim(),
        appId: v.appId ?? '',
        service: v.service ?? '',
        routerId: v.routerId ?? '',
        method: v.method,
        path: (v.path ?? '').trim(),
        queryKeys: queryTags(v.queryKeys).map(({ key }) => key),
        strictQueryKeys: v.strictQueryKeys,
        parameters: ruleParameters(v.parameters),
        description: (v.description ?? '').trim(),
        isLimit: v.isLimit,
        perMinute: v.perMinute ?? 1000,
        perHour: v.perHour ?? 6000,
        perDay: v.perDay ?? 10000,
        needAuthorize: v.needAuthorize,
        enabled: v.enabled,
        default: rule?.default ?? false,
        revision: rule?.revision,
      }
      return write(body)
    },
    {
      success: editing ? R.saved : R.created,
      invalidate: [gatewayKeys.rules(env), ...(rule ? [gatewayKeys.rule(env, rule.id)] : [])],
      onClose,
    },
  )

  const upstreamList = upstreams.data?.items ?? []

  return (
    <FormDrawer
      open
      size={720}
      title={rule ? R.edit(rule.name) : R.create}
      {...save.drawerProps}
      readOnly={uncertain}
      dirty={!uncertain && save.dirty}
      submitText={editing ? A.common.save : A.common.create}
    >
      <Form
        {...save.formProps}
        disabled={uncertain || save.submitting}
        initialValues={{
          name: rule?.name ?? '',
          appId: rule?.appId || undefined,
          service: rule?.upstreamAlias || rule?.service || undefined,
          routerId: rule?.routerId || undefined,
          method: rule?.method ?? 'GET',
          path: rule?.path ?? '/',
          enabled: rule?.enabled ?? true,
          description: rule?.description ?? '',
          tags: labels(rule?.tags),
          queryKeys: rule?.queryKeys ?? [],
          strictQueryKeys: rule?.strictQueryKeys ?? false,
          parameters: (rule?.parameters ?? []).map((p) => ({ ...p, type: p?.type || 'config' })),
          isLimit: rule?.isLimit ?? true,
          perMinute: rule?.perMinute ?? 1000,
          perHour: rule?.perHour ?? 6000,
          perDay: rule?.perDay ?? 10000,
          needAuthorize: rule?.needAuthorize ?? false,
        }}
      >
        <FormSection>{R.form.secBasic}</FormSection>
        {!upstreams.isLoading && upstreamList.length === 0 && (
          <Notice type="warning">
            {R.form.upstreamEmptyHint}{' '}
            <Link to={envHref(env, 'api/upstreams')}>{R.form.upstreamEmptyLink}</Link>
          </Notice>
        )}
        <div className="grid grid-cols-12 gap-x-6">
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item
              name="name"
              label={R.form.name}
              rules={[{ required: true, whitespace: true, message: R.form.nameRequired }]}
            >
              <Input maxLength={150} autoFocus={!editing} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item name="appId" label={R.form.app} extra={M.ownershipHint}>
              <Select
                clearable
                searchable
                placeholder={R.form.appPlaceholder}
                options={(access.apps && !apps.error ? (apps.data?.applications ?? []) : []).map(
                  (a) => ({ value: a.slug, label: a.name || a.slug }),
                )}
              />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item
              name="service"
              label={R.form.upstream}
              dependencies={['routerId']}
              rules={[
                ({ getFieldValue }) => ({
                  validator: (_, value) =>
                    value || getFieldValue('routerId')
                      ? Promise.resolve()
                      : Promise.reject(new Error(R.form.needUpstreamOrRouter)),
                }),
              ]}
            >
              <Select
                clearable
                searchable
                loading={upstreams.isLoading}
                placeholder={R.form.upstreamPlaceholder}
                options={upstreamList.map((u) => ({
                  value: u.alias,
                  label: u.name || u.alias,
                  disabled: !u.enabled,
                }))}
              />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item name="routerId" label={R.form.router}>
              <Select
                clearable
                searchable
                loading={routers.isLoading}
                placeholder={R.form.routerPlaceholder}
                options={[
                  ...((routers.data?.items ?? []).some((rt) => rt.isDefault && rt.enabled) ||
                  rule?.routerId === 'default'
                    ? [{ value: 'default', label: M.defaultRoute }]
                    : []),
                  ...(routers.data?.items ?? [])
                    .filter((rt) => rt.id !== 'default')
                    .map((rt) => ({ value: rt.id, label: rt.name, disabled: !rt.enabled })),
                ]}
              />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item name="method" label={R.form.method} rules={[{ required: true }]}>
              <Select options={METHODS.map((m) => ({ value: m, label: m }))} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item
              name="path"
              label={R.form.path}
              rules={[{ required: true, whitespace: true, message: R.form.pathRequired }]}
            >
              <Input placeholder={R.form.pathPlaceholder} maxLength={256} spellCheck={false} />
            </Form.Item>
          </div>
        </div>
        <Form.Item
          name="tags"
          label={T.tags}
          extra={T.hint}
          normalize={(v: string[]) => (v.every(validTag) ? labels(v) : v)}
          rules={[
            {
              validator: (_, v: string[]) =>
                Array.isArray(v) && v.every(validTag)
                  ? Promise.resolve()
                  : Promise.reject(new Error(T.invalid)),
            },
          ]}
        >
          <Select multiple creatable popup={false} clearable placeholder={T.add} />
        </Form.Item>
        <Form.Item name="enabled" label={R.form.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="description" label={R.form.description}>
          <Textarea autoResize={{ minRows: 2, maxRows: 4 }} maxLength={512} />
        </Form.Item>
        <FormSection>{R.form.secParams}</FormSection>
        <Form.Item name="queryKeys" label={R.form.queryKeys}>
          <Select
            multiple
            creatable
            popup={false}
            separators={[',']}
            placeholder={R.form.queryKeysPlaceholder}
            max={32}
          />
        </Form.Item>
        <Form.Item name="strictQueryKeys" label={R.form.strictQuery} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.List name="parameters">
          {(fields, { add, remove: removeRow }, { errors }) => (
            <>
              {fields.map(({ key, name }) => (
                <ParameterFields key={key} index={name} remove={() => removeRow(name)} />
              ))}
              <div>
                <Button
                  variant="outline"
                  size="sm"
                  aria-invalid={!!errors.length}
                  aria-describedby={errors.length ? 'mapping-errors' : undefined}
                  onClick={() => add({ type: 'query', source: '', target: '' })}
                >
                  <Plus aria-hidden />
                  {R.form.addParam}
                </Button>
                {!!errors.length && (
                  <div id="mapping-errors" role="alert" className="mt-1 text-13 text-destructive">
                    {errors}
                  </div>
                )}
              </div>
            </>
          )}
        </Form.List>
        <FormSection>{R.form.secLimit}</FormSection>
        <Form.Item name="isLimit" label={R.form.isLimit} valuePropName="checked">
          <Switch />
        </Form.Item>
        {isLimit !== false && (
          <div className="grid grid-cols-12 gap-x-6">
            <div className="col-span-12 min-w-0 lg:col-span-4">
              <Form.Item name="perMinute" label={R.form.perMinute} rules={[{ required: true }]}>
                <NumberInput min={1} max={6000} />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-4">
              <Form.Item name="perHour" label={R.form.perHour}>
                <NumberInput min={0} max={360000} />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-4">
              <Form.Item name="perDay" label={R.form.perDay}>
                <NumberInput min={0} max={8640000} />
              </Form.Item>
            </div>
          </div>
        )}
        <FormSection>{R.form.secAuth}</FormSection>
        <Form.Item name="needAuthorize" label={R.form.needAuthorize} valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}
