// 接口路由（docs/design/页面设计.md 7.10，P1）：统一的协议和域名地址，供接口引用；编辑用抽屉。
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
  useGatewayRouters,
  type GatewayRouter,
  type GatewayRouterInput,
} from '../api'
import {
  Button,
  type Column,
  DataTable,
  Form,
  FormDrawer,
  Input,
  Mono,
  RowActions,
  Select,
  StatusDot,
  Switch,
  Tag,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const A = msg.api
const RT = A.routes

const address = (r: GatewayRouter) => `${r.urlType.replace(/:\/\/$/, '')}://${r.domainName}`

export function RoutersPage() {
  return (
    <GatewayScope write="gateway.rule:write">
      {(env, canWrite) => <Routers env={env} canWrite={canWrite} />}
    </GatewayScope>
  )
}

function Routers({ env, canWrite }: { env: string; canWrite: boolean }) {
  const { env: envObj } = useCurrentEnvironment()
  const isProd = normalizeEnvClass(envObj?.class) === 'production'
  const confirm = useConfirm()
  const list = useListState()
  const routers = useGatewayRouters(env)
  const [drawer, setDrawer] = useState<{ item?: GatewayRouter } | null>(null)

  const rows = useMemo(() => {
    const q = list.q.toLowerCase()
    return (routers.error ? [] : (routers.data?.items ?? [])).filter(
      (r) => !q || r.name.toLowerCase().includes(q) || address(r).toLowerCase().includes(q),
    )
  }, [routers.data, routers.error, list.q])

  const remove = useAction((id: string) => gatewayApi.deleteRouter(env, id), {
    success: RT.routers.deleted,
    invalidate: [gatewayKeys.routers(env)],
    errorToast: false,
  })

  const columns: Column<GatewayRouter>[] = [
    {
      key: 'name',
      title: RT.routers.cols.name,
      width: 200,
      render: (_, r) => <span className="font-semibold">{r.name}</span>,
    },
    {
      key: 'domain',
      title: RT.routers.cols.domain,
      width: 288,
      render: (_, r) => <Mono>{address(r)}</Mono>,
    },
    {
      key: 'isDefault',
      title: RT.routers.cols.isDefault,
      width: 96,
      render: (_, r) => (r.isDefault ? <Tag>{A.common.yes}</Tag> : msg.common.empty),
    },
    {
      key: 'status',
      title: RT.routers.cols.status,
      width: 96,
      render: (_, r) => (
        <StatusDot tone={r.enabled ? 'success' : 'neutral'}>
          {r.enabled ? A.common.enabled : A.common.disabled}
        </StatusDot>
      ),
    },
    {
      key: 'updatedAt',
      title: RT.routers.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    ...(canWrite
      ? [
          {
            key: 'ops',
            title: RT.routers.cols.actions,
            width: 120,
            render: (_: unknown, r: GatewayRouter) => (
              <RowActions
                actions={[
                  { key: 'edit', label: A.common.edit, onClick: () => setDrawer({ item: r }) },
                  {
                    key: 'delete',
                    label: A.common.delete,
                    danger: true,
                    onClick: () =>
                      void confirm({
                        title: RT.routers.deleteTitle(r.name),
                        content: RT.routers.deleteBody,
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
      <DataTable<GatewayRouter>
        id="api.routes"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: RT.routers.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: routers.dataUpdatedAt,
          onRefresh: () => void routers.refetch(),
          refreshing: routers.isFetching,
          actions: canWrite && (
            <Button onClick={() => setDrawer({})}>
              <Plus aria-hidden />
              {RT.routers.create}
            </Button>
          ),
        }}
        columns={columns}
        rowKey={(r) => r.id}
        data={
          routers.data
            ? rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize)
            : undefined
        }
        query={routers}
        total={rows.length}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={(p, ps) => list.setPage(p, ps)}
        empty={{
          title: RT.routers.emptyTitle,
          description: RT.routers.emptyDesc,
          action: canWrite ? (
            <Button onClick={() => setDrawer({})}>{RT.routers.create}</Button>
          ) : undefined,
        }}
        noMatch={list.filtered && { title: RT.routers.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav['api.routes']}
      />
      {canWrite && drawer && (
        <RouterDrawer
          key={drawer.item?.id}
          env={env}
          item={drawer.item}
          onClose={() => setDrawer(null)}
        />
      )}
    </>
  )
}

function RouterDrawer({
  env,
  item,
  onClose,
}: {
  env: string
  item?: GatewayRouter
  onClose: () => void
}) {
  const [form] = Form.useForm<GatewayRouterInput>()
  const save = useGatewaySave(
    form,
    (v: GatewayRouterInput) => {
      const body: GatewayRouterInput = {
        name: v.name.trim(),
        urlType: v.urlType,
        domainName: v.domainName.trim(),
        isDefault: !!v.isDefault,
      }
      return item ? gatewayApi.updateRouter(env, item.id, body) : gatewayApi.createRouter(env, body)
    },
    {
      success: item ? RT.routers.saved : RT.routers.created,
      invalidate: [gatewayKeys.routers(env)],
      onClose,
    },
  )
  return (
    <FormDrawer
      open
      {...save.drawerProps}
      title={item ? RT.routers.edit(item.name) : RT.routers.create}
      submitText={item ? A.common.save : A.common.create}
    >
      <Form
        {...save.formProps}
        initialValues={{
          name: item?.name ?? '',
          urlType: item?.urlType.replace(/:\/\/$/, '') ?? 'https',
          domainName: item?.domainName ?? '',
          isDefault: item?.isDefault ?? false,
        }}
      >
        <Form.Item
          name="name"
          label={RT.routers.name}
          rules={[{ required: true, whitespace: true, message: RT.routers.nameRequired }]}
        >
          <Input maxLength={128} autoFocus={!item} />
        </Form.Item>
        <Form.Item name="urlType" label={RT.routers.urlType} rules={[{ required: true }]}>
          <Select
            options={[
              { value: 'https', label: 'HTTPS' },
              { value: 'http', label: 'HTTP' },
            ]}
          />
        </Form.Item>
        <Form.Item
          name="domainName"
          label={RT.routers.domain}
          rules={[{ required: true, whitespace: true, message: RT.routers.domainRequired }]}
        >
          <Input placeholder={RT.routers.domainPlaceholder} maxLength={256} spellCheck={false} />
        </Form.Item>
        <Form.Item name="isDefault" label={RT.routers.isDefault} valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}
