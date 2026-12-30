// 配置中心（页面设计「配置中心」）：按标签分组的键值配置。左栏标签，右栏是所选标签的配置项，搜索和分页都在服务端。
// 新建和编辑配置项是盖在列表上的对话框（config/items/new、config/items/{id}/edit）；一次录入很多用“批量粘贴”。
import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ClipboardPaste, Plus } from 'lucide-react'
import type { ConfigItem, ConfigLabel, ConfigLabelInput } from '@/api/schema'
import { msg } from '@/i18n'
import { envHref } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { useLastPage, useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import {
  configCenterKey,
  configChangeKeys,
  configScopeName,
  configLabelsQuery,
  readConfigItems,
} from '@/lib/query/config'
import { useLocation } from '@/lib/router'
import { configApi } from '../api'
import { BatchPaste } from '../sections/BatchPaste'
import { compact } from '@/lib/utils'
import { useDeleteConfirm, useEnvAccess } from '../util'
import {
  Button,
  type Column,
  DataTable,
  Form,
  FormEditor,
  Input,
  Mono,
  NameLink,
  Person,
  RowActions,
  SideList,
  SplitPanel,
  Tag,
  Textarea,
  Time,
  TIME_WIDTH,
  useOpenOverlay,
} from '@/kit'

const T = msg.config
const ALL = 'all'
const ENV = 'environment'
const SERVICE = 'service'

export function ConfigCenterPage() {
  const { env, can } = useEnvAccess()
  const canWrite = can('config.item:write')
  const location = useLocation()
  const open = useOpenOverlay()
  const confirmDelete = useDeleteConfirm()
  const list = useListState({ filterKeys: ['label'] })
  const selected = list.filters.label ?? ALL
  const labels = useQuery(configLabelsQuery(env))
  const query = {
    q: list.q,
    ...(selected === ENV || selected === SERVICE
      ? { scope: selected }
      : { labelId: list.filters.label }),
    page: list.page,
    pageSize: list.pageSize,
  }
  const items = useQuery({
    queryKey: [...configCenterKey(env), 'items', query],
    queryFn: ({ signal }) => readConfigItems(env, query, signal),
  })
  useLastPage(list, items.data?.total)
  const [label, setLabel] = useState<{ edit?: ConfigLabel }>()
  const [pasting, setPasting] = useState<string>()
  const target = labels.data?.items.find((l) => l.id === selected)
  const validScope = selected === ALL || selected === ENV || selected === SERVICE || !!target
  const scopeKey = `${env}:${selected}`

  const removeItem = useAction((id: string) => configApi.deleteItem(env, id), {
    success: T.items.deleted,
    invalidate: configChangeKeys(env),
    errorToast: false,
  })
  const removeLabel = useAction((id: string) => configApi.deleteLabel(env, id), {
    success: T.groups.deleted,
    invalidate: configChangeKeys(env),
    errorToast: false,
    onSuccess: (_, id) => {
      if (selected === id) list.setFilter('label', undefined)
    },
  })

  // 新建带上列表的查询参数，正在看的标签就是新配置项的标签
  const createItem = () =>
    open({ pathname: envHref(env, 'config/items/new'), search: location.search })
  const itemHref = (id: string) => envHref(env, `config/items/${encodeURIComponent(id)}`)

  const columns = compact<Column<ConfigItem>>([
    {
      key: 'key',
      title: T.items.cols.key,
      width: 256,
      ellipsis: true,
      render: (_, r) => (
        <NameLink to={itemHref(r.id)}>
          <Mono>{r.key}</Mono>
        </NameLink>
      ),
    },
    (selected === ALL || selected === SERVICE) && {
      key: 'group',
      title: selected === SERVICE ? T.itemForm.service : T.items.cols.group,
      width: 184,
      ellipsis: true,
      render: (_, r) => (selected === SERVICE ? r.serviceName : configScopeName(r)),
    },
    {
      // 值列不定宽，吃掉剩下的宽度；放不下的省略，悬停看全文（DESIGN.md「表格」）
      key: 'value',
      title: T.items.cols.value,
      render: (_, r) =>
        r.sensitive ? (
          <Tag>{T.items.encrypted}</Tag>
        ) : (
          <span title={r.value}>
            <Mono>{r.value || msg.common.empty}</Mono>
          </span>
        ),
    },
    {
      key: 'description',
      title: T.groups.cols.description,
      width: 160,
      ellipsis: true,
      showFrom: 1240,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'updatedBy',
      title: T.items.cols.updatedBy,
      width: 116,
      showFrom: 900,
      render: (_, r) => <Person name={formatActorName(r.updatedBy)} />,
    },
    {
      key: 'updatedAt',
      title: T.items.cols.updatedAt,
      width: TIME_WIDTH,
      showFrom: 900,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    canWrite && {
      key: 'ops',
      title: T.items.cols.actions,
      width: 120,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: 'edit', label: T.common.edit, onClick: () => open(itemHref(r.id) + '/edit') },
            {
              key: 'delete',
              label: T.common.delete,
              danger: true,
              onClick: () =>
                void confirmDelete({
                  title: T.items.deleteTitle(r.key),
                  content: T.items.deleteBody,
                  name: r.key,
                  okText: T.common.delete,
                  onOk: () => removeItem.mutateAsync(r.id),
                }),
            },
          ]}
        />
      ),
    },
  ])

  const labelMenu = (l: ConfigLabel) => [
    { key: 'edit', label: T.groups.edit, onClick: () => setLabel({ edit: l }) },
    {
      key: 'delete',
      label: T.groups.deleteLabel,
      danger: true,
      onClick: () =>
        void confirmDelete({
          title: T.groups.deleteTitle(l.name),
          content: T.groups.deleteBody,
          name: l.name,
          okText: T.common.delete,
          onOk: () => removeLabel.mutateAsync(l.id),
        }),
    },
  ]
  const inEnv = labels.data?.environmentCount
  const inServices = labels.data?.serviceCount
  const inAll = labels.data?.items.reduce(
    (n, l) => n + l.itemCount,
    (inEnv ?? 0) + (inServices ?? 0),
  )

  return (
    <>
      <SplitPanel
        side={
          <SideList
            label={T.items.group}
            groups={[
              {
                label: T.items.group,
                items: [
                  { key: ALL, label: T.items.allGroups, count: inAll },
                  { key: ENV, label: T.items.environment, count: inEnv },
                  { key: SERVICE, label: T.items.service, count: inServices },
                  ...(labels.data?.items ?? []).map((l) => ({
                    key: l.id,
                    label: l.name,
                    count: l.itemCount,
                    title: l.description || l.name,
                    menu: canWrite ? labelMenu(l) : undefined,
                  })),
                ],
              },
            ]}
            selected={selected}
            onSelect={(key) => list.setFilter('label', key === ALL ? undefined : key)}
            create={canWrite ? { label: T.groups.create, onClick: () => setLabel({}) } : undefined}
          />
        }
      >
        <DataTable<ConfigItem>
          id="config.items"
          variant="bare"
          columns={columns}
          rowKey={(r) => r.id}
          data={items.data?.items}
          query={items}
          total={items.data?.total}
          page={list.page}
          pageSize={list.pageSize}
          onPageChange={list.setPage}
          empty={{
            title: T.items.emptyTitle,
            description: T.items.emptyDesc,
            action: canWrite ? (
              <Button disabled={!validScope} onClick={createItem}>
                {T.items.create}
              </Button>
            ) : undefined,
          }}
          noMatch={list.filtered && { title: T.items.noMatch, onClear: list.reset }}
          ariaLabel={msg.shell.nav['config.items']}
          toolbar={{
            search: { value: list.q, onChange: list.setQ, placeholder: T.items.search },
            filtered: list.filtered,
            onReset: list.reset,
            updatedAt: items.dataUpdatedAt,
            onRefresh: () => {
              void items.refetch()
              void labels.refetch()
            },
            refreshing: items.isFetching,
            actions: canWrite && (
              <div className="flex items-center gap-2">
                <Button
                  variant="outline"
                  disabled={!validScope}
                  onClick={() => setPasting(scopeKey)}
                >
                  <ClipboardPaste aria-hidden />
                  {T.paste.action}
                </Button>
                <Button disabled={!validScope} onClick={createItem}>
                  <Plus aria-hidden />
                  {T.items.create}
                </Button>
              </div>
            ),
          }}
        />
      </SplitPanel>
      {label && <LabelEditor env={env} label={label.edit} onClose={() => setLabel(undefined)} />}
      {pasting === scopeKey && validScope && canWrite && (
        <BatchPaste
          env={env}
          label={target}
          service={selected === SERVICE}
          onClose={() => setPasting(undefined)}
        />
      )}
    </>
  )
}

function LabelEditor({
  env,
  label,
  onClose,
}: {
  env: string
  label?: ConfigLabel
  onClose: () => void
}) {
  const [form] = Form.useForm<ConfigLabelInput>()
  return (
    <FormEditor<ConfigLabelInput>
      as="modal"
      title={label ? T.groups.editTitle(label.name) : T.groups.create}
      submitText={label ? msg.common.save : msg.common.create}
      form={form}
      initial={{ name: label?.name, description: label?.description }}
      save={(values) => configApi.saveLabel(env, label?.id, values)}
      saved={T.groups.saved}
      invalidate={[configCenterKey(env)]}
      onClose={onClose}
    >
      <Form.Item
        name="name"
        label={T.groups.name}
        rules={[{ required: true, whitespace: true, message: T.groups.nameRequired }]}
      >
        <Input />
      </Form.Item>
      <Form.Item name="description" label={T.groups.description}>
        <Textarea autoResize={{ minRows: 2, maxRows: 4 }} />
      </Form.Item>
    </FormEditor>
  )
}
