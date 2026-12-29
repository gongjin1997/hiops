// 基础数据（页面设计「基础数据」）：企业 › 区域 › 安全域的树形表格，是这三级数据的唯一来源，主机和区域规则直接引用。
import { useMemo, useState } from 'react'
import { Plus } from 'lucide-react'
import type { MasterDataInput, MasterDataItem } from '@/api/schema'
import { msg } from '@/i18n'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { useMasterData } from '@/lib/query/config'
import { assetKey } from '@/lib/query/hosts'
import { masterDataApi } from '../api'
import { compact } from '@/lib/utils'
import { useDeleteConfirm, useEnvAccess } from '../util'
import {
  Button,
  type Column,
  DataTable,
  Form,
  FormEditor,
  Input,
  KindTag,
  Mono,
  RowActions,
  Textarea,
} from '@/kit'

const M = msg.config.masterData
const LEVELS = ['enterprise', 'region', 'security_domain'] as const
const nextLevel = (item?: MasterDataItem) => LEVELS[item ? LEVELS.indexOf(item.level) + 1 : 0]
const KINDS = { enterprise: 'enterprise', region: 'region', security_domain: 'zone' } as const

interface Row extends MasterDataItem {
  /** 直接下级有几个，不受搜索影响 */
  below: number
  children?: Row[]
}

/** 命中的节点连同它的各级上级一起留下，拼成树。 */
function buildTree(items: MasterDataItem[], hit: (item: MasterDataItem) => boolean) {
  const byId = new Map(items.map((item) => [item.id, item]))
  const below = new Map<string, number>()
  const keep = new Set<string>()
  for (const item of items) {
    below.set(item.parentId, (below.get(item.parentId) ?? 0) + 1)
    if (!hit(item)) continue
    for (let at: MasterDataItem | undefined = item; at; at = byId.get(at.parentId)) keep.add(at.id)
  }
  const rows = new Map<string, Row>()
  for (const item of items)
    if (keep.has(item.id)) rows.set(item.id, { ...item, below: below.get(item.id) ?? 0 })
  const roots: Row[] = []
  for (const row of rows.values()) {
    const parent = rows.get(row.parentId)
    if (parent) (parent.children ??= []).push(row)
    else roots.push(row)
  }
  return { roots, count: rows.size, parents: items.filter((i) => below.has(i.id)).map((i) => i.id) }
}

export function MasterDataPage() {
  const { env, can } = useEnvAccess()
  const canWrite = can('config.masterdata:write')
  const list = useListState({ filterKeys: ['level'] })
  const query = useMasterData(env)
  const confirmDelete = useDeleteConfirm()
  const [editing, setEditing] = useState<{ item?: MasterDataItem; parent?: MasterDataItem }>()
  // 默认全部展开，只记住收起的
  const [closed, setClosed] = useState<string[]>([])
  const remove = useAction((id: string) => masterDataApi.remove(env, id), {
    success: M.deleted,
    invalidate: [assetKey(env)],
    errorToast: false,
  })
  const { q } = list
  const { level } = list.filters
  const tree = useMemo(() => {
    const word = q.toLowerCase()
    return (
      query.data &&
      buildTree(
        query.data,
        (item) =>
          (!word || [item.name, item.code].some((text) => text.toLowerCase().includes(word))) &&
          (!level || item.level === level),
      )
    )
  }, [query.data, q, level])

  const columns = compact<Column<Row>>([
    {
      key: 'name',
      title: M.cols.name,
      ellipsis: true,
      render: (_, r) => (
        <span className="font-medium" title={r.name}>
          {r.name}
        </span>
      ),
    },
    {
      key: 'level',
      title: M.cols.level,
      width: 104,
      render: (_, r) => <KindTag kind={KINDS[r.level]}>{M.levels[r.level]}</KindTag>,
    },
    {
      key: 'code',
      title: M.cols.code,
      width: 136,
      maxWidth: 220,
      ellipsis: true,
      render: (_, r) => (r.code ? <Mono>{r.code}</Mono> : msg.common.empty),
    },
    {
      key: 'hosts',
      title: M.cols.hosts,
      width: 80,
      align: 'right',
      render: (_, r) => r.hostCount,
    },
    {
      key: 'rules',
      title: M.cols.rules,
      width: 96,
      align: 'right',
      render: (_, r) => (r.level === 'enterprise' ? msg.common.empty : r.ruleCount),
    },
    {
      key: 'description',
      title: M.cols.description,
      ellipsis: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    canWrite && {
      key: 'ops',
      title: M.cols.actions,
      width: 212,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: 'edit', label: M.edit, onClick: () => setEditing({ item: r }) },
            nextLevel(r) && {
              key: 'child',
              label: M.addTitle(M.levels[nextLevel(r)]),
              onClick: () => setEditing({ parent: r }),
            },
            {
              key: 'delete',
              label: M.delete,
              danger: true,
              disabled: r.below + r.hostCount + r.ruleCount > 0,
              disabledReason: M.inUse(r.below, r.hostCount, r.ruleCount),
              onClick: () =>
                void confirmDelete({
                  title: M.deleteTitle(r.name),
                  content: M.deleteBody,
                  name: r.name,
                  okText: M.delete,
                  onOk: () => remove.mutateAsync(r.id),
                }),
            },
          ]}
        />
      ),
    },
  ])

  return (
    <>
      <DataTable<Row>
        id="config.masterData"
        columns={columns}
        rowKey={(r) => r.id}
        data={tree?.roots}
        query={query}
        total={tree?.count}
        expansion={{
          children: (r) => r.children,
          expanded: tree?.parents.filter((id) => !closed.includes(id)) ?? [],
          onChange: (open) => setClosed(tree?.parents.filter((id) => !open.includes(id)) ?? []),
        }}
        empty={{
          title: M.emptyTitle,
          description: M.emptyDesc,
          action: canWrite ? <Button onClick={() => setEditing({})}>{M.create}</Button> : undefined,
        }}
        noMatch={list.filtered && { title: M.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav['config.masterdata']}
        toolbar={{
          search: { value: q, onChange: list.setQ, placeholder: M.search },
          filters: [
            {
              key: 'level',
              label: M.level,
              value: level,
              onChange: (v) => list.setFilter('level', v),
              options: LEVELS.map((value) => ({ value, label: M.levels[value] })),
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: canWrite && (
            <Button onClick={() => setEditing({})}>
              <Plus aria-hidden />
              {M.create}
            </Button>
          ),
        }}
      />
      {editing && <Editor env={env} {...editing} onClose={() => setEditing(undefined)} />}
    </>
  )
}

/** 层级由上级决定，上级定了不能改：主机和规则认的是编号，挪动会让它们的归属跟着变。 */
function Editor({
  env,
  item,
  parent,
  onClose,
}: {
  env: string
  item?: MasterDataItem
  parent?: MasterDataItem
  onClose: () => void
}) {
  const [form] = Form.useForm<MasterDataInput>()
  const level = M.levels[item?.level ?? nextLevel(parent)]
  return (
    <FormEditor<MasterDataInput>
      as="modal"
      title={
        item
          ? M.editTitle(item.name)
          : parent
            ? M.childTitle(level, parent.name)
            : M.addTitle(level)
      }
      submitText={item ? msg.common.save : msg.common.create}
      form={form}
      initial={{ name: item?.name, code: item?.code, description: item?.description }}
      save={(values) =>
        item
          ? masterDataApi.update(env, item.id, values)
          : masterDataApi.create(env, { ...values, parentId: parent?.id })
      }
      saved={M.saved}
      invalidate={[assetKey(env)]}
      onClose={onClose}
    >
      <Form.Item
        name="name"
        label={M.name}
        rules={[{ required: true, whitespace: true, message: M.nameRequired }]}
      >
        <Input />
      </Form.Item>
      <Form.Item name="code" label={M.code} extra={M.codeHint}>
        <Input spellCheck={false} />
      </Form.Item>
      <Form.Item name="description" label={M.description}>
        <Textarea autoResize={{ minRows: 2, maxRows: 5 }} />
      </Form.Item>
    </FormEditor>
  )
}
