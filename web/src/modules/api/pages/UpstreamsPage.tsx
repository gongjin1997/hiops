// 上游服务（docs/design/页面设计.md 7.10，P1）：接口只能转发到这里登记的地址；写操作要 gateway.upstream:write，修改和删除走 L2 确认。
import { useMemo, useState } from 'react'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { normalizeEnvClass, useCurrentEnvironment } from '@/lib/env'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { GatewayScope } from '../GatewayScope'
import { useGatewaySave } from '../useGatewaySave'
import {
  gatewayApi,
  gatewayKeys,
  useGatewayUpstreams,
  type GatewayUpstream,
  type GatewayUpstreamInput,
} from '../api'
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
  StatusDot,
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
  const [drawer, setDrawer] = useState<{ item?: GatewayUpstream } | null>(null)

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

  const columns: Column<GatewayUpstream>[] = [
    {
      key: 'name',
      title: RT.upstreams.cols.name,
      width: 168,
      render: (_, r) => <span className="font-semibold">{r.name}</span>,
    },
    {
      key: 'alias',
      title: RT.upstreams.cols.alias,
      width: 128,
      render: (_, r) => <Mono>{r.alias}</Mono>,
    },
    {
      key: 'baseUrl',
      title: RT.upstreams.cols.baseUrl,
      width: 232,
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
      width: 136,
      render: (_, r) => (r.healthCheckPath ? <Mono>{r.healthCheckPath}</Mono> : msg.common.empty),
    },
    {
      key: 'status',
      title: RT.upstreams.cols.status,
      width: 96,
      render: (_, r) => (
        <StatusDot tone={r.enabled ? 'success' : 'neutral'}>
          {r.enabled ? A.common.enabled : A.common.disabled}
        </StatusDot>
      ),
    },
    ...(canWrite
      ? [
          {
            key: 'ops',
            title: RT.upstreams.cols.actions,
            width: 120,
            render: (_: unknown, r: GatewayUpstream) => (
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
            ),
          },
        ]
      : []),
  ]

  return (
    <>
      <DataTable<GatewayUpstream>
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
        data={
          upstreams.data
            ? rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize)
            : undefined
        }
        query={upstreams}
        total={rows.length}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={(p, ps) => list.setPage(p, ps)}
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
  item?: GatewayUpstream
  onClose: () => void
}) {
  const [form] = Form.useForm<GatewayUpstreamInput>()
  const save = useGatewaySave(
    form,
    (v: GatewayUpstreamInput) => {
      const body: GatewayUpstreamInput = {
        alias: v.alias.trim(),
        name: v.name.trim(),
        baseUrl: v.baseUrl.trim(),
        timeoutMs: v.timeoutMs || 15000,
        healthCheckPath: (v.healthCheckPath ?? '').trim(),
        description: (v.description ?? '').trim(),
        enabled: v.enabled,
      }
      return item
        ? gatewayApi.updateUpstream(env, item.id, body)
        : gatewayApi.createUpstream(env, body)
    },
    {
      success: item ? RT.upstreams.saved : RT.upstreams.created,
      invalidate: [gatewayKeys.upstreams(env)],
      onClose,
      lockedAlias: !!item,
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
      submitText={item ? A.common.save : A.common.create}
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
