// 上游服务（页面设计「上游服务」，列表模式）：接口只能转发到这里登记的地址；写操作要 gateway.upstream:write，修改和删除走普通确认。
import { useMemo, useState } from 'react'

import type { Upstream, UpstreamInput } from '@/api/schema'
import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { normalizeEnvClass, useCurrentEnvironment } from '@/lib/env'
import { useListState, localPage } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { GatewayScope } from '../GatewayScope'
import { useGatewaySave } from '../useGatewaySave'
import { gatewayApi, gatewayKeys, useGatewayUpstreams } from '../api'
import {
  Button,
  type Column,
  DataTable,
  Form,
  FormDrawer,
  Input,
  Mono,
  NumberInput,
  RowActions,
  Status,
  Tag,
  Switch,
  Textarea,
  useConfirm,
} from '@/kit'

const A = msg.api
const RT = A.routes

export function UpstreamsPage() {
  return (
    <GatewayScope write="gateway.upstream:write">
      {(env, canWrite) => <Upstreams env={env} canWrite={canWrite} />}
    </GatewayScope>
  )
}

function Upstreams({ env, canWrite }: { env: string; canWrite: boolean }) {
  const { env: envObj } = useCurrentEnvironment()
  const isProd = normalizeEnvClass(envObj?.class) === 'production'
  const confirm = useConfirm()
  const list = useListState()
  const upstreams = useGatewayUpstreams(env)
  const [drawer, setDrawer] = useState<{ item?: Upstream } | null>(null)

  const rows = useMemo(() => {
    const q = list.q.toLowerCase()
    return (upstreams.error ? [] : (upstreams.data?.items ?? [])).filter(
      (u) =>
        !q ||
        u.name.toLowerCase().includes(q) ||
        u.alias.toLowerCase().includes(q) ||
        u.baseUrl.toLowerCase().includes(q),
    )
  }, [upstreams.data, upstreams.error, list.q])

  const remove = useAction((id: string) => gatewayApi.deleteUpstream(env, id), {
    success: RT.upstreams.deleted,
    invalidate: [gatewayKeys.upstreams(env)],
    errorToast: false,
  })

  const columns: Column<Upstream>[] = [
    {
      key: 'name',
      title: RT.upstreams.cols.name,
      render: (_, r) => (
        <span className="flex min-w-0 items-center gap-2">
          <span className="truncate font-medium" title={r.name}>
            {r.name}
          </span>
          {r.source === 'integration' && <Tag>{msg.shell.nav['admin.integrations']}</Tag>}
        </span>
      ),
    },
    {
      key: 'alias',
      title: RT.upstreams.cols.alias,
      width: 128,
      maxWidth: 200,
      render: (_, r) => <Mono>{r.alias}</Mono>,
    },
    {
      key: 'baseUrl',
      title: RT.upstreams.cols.baseUrl,
      width: 232,
      maxWidth: 420,
      render: (_, r) => <Mono>{r.baseUrl}</Mono>,
    },
    {
      key: 'timeout',
      title: RT.upstreams.cols.timeout,
      width: 96,
      render: (_, r) => A.calls.ms(r.timeoutMs),
    },
    {
      key: 'health',
      title: RT.upstreams.cols.healthPath,
      width: 128,
      maxWidth: 200,
      render: (_, r) => (r.healthCheckPath ? <Mono>{r.healthCheckPath}</Mono> : msg.common.empty),
    },
    {
      key: 'status',
      title: RT.upstreams.cols.status,
      width: 96,
      render: (_, r) => <Status domain="switch" value={r.enabled ? 'active' : 'disabled'} />,
    },
    ...(canWrite
      ? [
          {
            key: 'ops',
            title: RT.upstreams.cols.actions,
            width: 120,
            render: (_: unknown, r: Upstream) =>
              r.source === 'environment' ? (
                <RowActions
                  actions={[
                    { key: 'edit', label: A.common.edit, onClick: () => setDrawer({ item: r }) },
                    {
                      key: 'delete',
                      label: A.common.delete,
                      danger: true,
                      onClick: () =>
                        void confirm({
                          title: RT.upstreams.deleteTitle(r.name),
                          content: RT.upstreams.deleteBody,
                          okText: A.common.delete,
                          danger: true,
                          typeToConfirm: isProd ? r.name : undefined,
                          onOk: () => remove.mutateAsync(r.id),
                        }),
                    },
                  ]}
                />
              ) : (
                msg.common.empty
              ),
          },
        ]
      : []),
  ]

  return (
    <>
      <DataTable<Upstream>
        id="api.upstreams"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: RT.upstreams.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: upstreams.dataUpdatedAt,
          onRefresh: () => void upstreams.refetch(),
          refreshing: upstreams.isFetching,
          actions: canWrite && (
            <Button onClick={() => setDrawer({})}>
              <Plus aria-hidden />
              {RT.upstreams.create}
            </Button>
          ),
        }}
        columns={columns}
        rowKey={(r) => r.id}
        {...localPage(list, upstreams.data ? rows : undefined)}
        query={upstreams}
        empty={{
          title: RT.upstreams.emptyTitle,
          description: RT.upstreams.emptyDesc,
          action: canWrite ? (
            <Button onClick={() => setDrawer({})}>{RT.upstreams.create}</Button>
          ) : undefined,
        }}
        noMatch={list.filtered && { title: RT.upstreams.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav['api.upstreams']}
      />
      {canWrite && drawer && (
        <UpstreamDrawer
          key={drawer.item?.id}
          env={env}
          item={drawer.item}
          onClose={() => setDrawer(null)}
        />
      )}
    </>
  )
}

function UpstreamDrawer({
  env,
  item,
  onClose,
}: {
  env: string
  item?: Upstream
  onClose: () => void
}) {
  const [form] = Form.useForm<UpstreamInput>()
  const save = useGatewaySave(
    form,
    (v: UpstreamInput) => {
      const body = {
        name: v.name?.trim(),
        baseUrl: v.baseUrl.trim(),
        timeoutMs: v.timeoutMs,
        healthCheckPath: (v.healthCheckPath ?? '').trim(),
        description: (v.description ?? '').trim(),
        enabled: v.enabled,
      }
      return item
        ? gatewayApi.updateUpstream(env, item.id, body)
        : gatewayApi.createUpstream(env, { ...body, alias: v.alias.trim() })
    },
    {
      success: item ? RT.upstreams.saved : RT.upstreams.created,
      invalidate: [gatewayKeys.upstreams(env)],
      onClose,
      confirm: item
        ? {
            title: RT.upstreams.updateConfirmTitle(item.name),
            content: RT.upstreams.updateConfirmBody,
            okText: A.common.save,
          }
        : undefined,
    },
  )

  return (
    <FormDrawer
      open
      {...save.drawerProps}
      title={item ? RT.upstreams.edit(item.name) : RT.upstreams.create}
      submitText={item ? A.common.save : msg.common.register}
    >
      <Form
        {...save.formProps}
        initialValues={{
          alias: item?.alias ?? '',
          name: item?.name ?? '',
          baseUrl: item?.baseUrl ?? '',
          timeoutMs: item?.timeoutMs ?? 15000,
          healthCheckPath: item?.healthCheckPath ?? '',
          description: item?.description ?? '',
          enabled: item?.enabled ?? true,
        }}
      >
        <Form.Item
          name="name"
          label={RT.upstreams.name}
          rules={[{ required: true, whitespace: true, message: RT.upstreams.nameRequired }]}
        >
          <Input maxLength={150} autoFocus={!item} />
        </Form.Item>
        <Form.Item
          name="alias"
          label={RT.upstreams.alias}
          extra={RT.upstreams.aliasHint}
          rules={[{ required: true, whitespace: true, message: RT.upstreams.aliasRequired }]}
        >
          <Input maxLength={64} disabled={!!item || save.submitting} spellCheck={false} />
        </Form.Item>
        <Form.Item
          name="baseUrl"
          label={RT.upstreams.baseUrl}
          rules={[{ required: true, whitespace: true, message: RT.upstreams.baseUrlRequired }]}
        >
          <Input placeholder={RT.upstreams.baseUrlPlaceholder} maxLength={512} spellCheck={false} />
        </Form.Item>
        <Form.Item name="timeoutMs" label={RT.upstreams.timeoutMs} rules={[{ required: true }]}>
          <NumberInput min={100} max={300000} />
        </Form.Item>
        <Form.Item name="healthCheckPath" label={RT.upstreams.healthCheckPath}>
          <Input placeholder={RT.upstreams.healthPlaceholder} maxLength={256} spellCheck={false} />
        </Form.Item>
        <Form.Item name="description" label={RT.upstreams.description}>
          <Textarea autoResize={{ minRows: 2, maxRows: 4 }} maxLength={512} />
        </Form.Item>
        <Form.Item name="enabled" label={RT.upstreams.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}
