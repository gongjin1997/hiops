// 基础数据（页面设计「基础数据」，列表模式）：企业 › 区域 › 安全域的树形表格，是这三级数据的唯一来源，主机和区域规则直接引用。
// 行操作：编辑在第一位，企业和区域接着是新增下级，其余（复制、删除）在“更多”里；有下级时不能删，说明下级数。
import { useEffect, useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { Plus } from 'lucide-react'
import type { MasterDataWriteRequest, MasterDataItem } from '@/api/schema'
import { msg } from '@/i18n'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { compact } from '@/lib/utils'
import { assetKey, masterLevels as LEVELS, useMasterData } from '@/lib/query/tree'
import { masterDataApi } from '../api'
import { masterBody, useCatalogEditor, useCatalogSave } from '../catalogForms'
import F from '../catalogMessages.json'
import { useDeleteConfirm, useEnvAccess } from '../util'
import s from '../config.module.css'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  ForbiddenState,
  Form,
  FormModal,
  Input,
  KindTag,
  Mono,
  PageLoading,
  RowActions,
  Select,
  Tag,
  Textarea,
} from '@/kit'

const M = msg.config.masterData
const EMPTY: MasterDataItem[] = []
const KINDS = { enterprise: 'enterprise', region: 'region', security_domain: 'zone' } as const
const childLevel = (t: MasterDataItem['sourceType']) => LEVELS[LEVELS.indexOf(t) + 1]
const types = LEVELS.map((value) => ({ value, label: M.types[value] }))

interface Row extends MasterDataItem {
  children?: Row[]
}

type Editing = {
  mode: 'new' | 'edit' | 'child' | 'copy'
  node?: MasterDataItem
  parent?: MasterDataItem
}

export function MasterDataPage() {
  const { env, can, loading } = useEnvAccess()
  const canRead = can('config.item:read')
  const canWrite = can('config.masterdata:write')
  if (loading) return <PageLoading />
  if (!canRead) return <ForbiddenState />
  return (
    <ConfirmProvider key={`${env}:${canRead ? 1 : 0}:${canWrite ? 1 : 0}`}>
      <MasterDataContent env={env} />
    </ConfirmProvider>
  )
}

function MasterDataContent({ env }: { env: string }) {
  const client = useQueryClient()
  const list = useListState({ filterKeys: ['type'] })
  const data = useMasterData(env)
  const {
    allowed: canWrite,
    current: editing,
    show: setEditing,
    close,
  } = useCatalogEditor<Editing>(env, 'config.masterdata:write')
  const confirmDelete = useDeleteConfirm()
  const remove = useAction((id: string) => masterDataApi.remove(env, id), {
    success: M.deleted,
    invalidate: [assetKey(env)],
    errorToast: false,
  })

  const onRemoveError = (err: unknown) => {
    if (isApiError(err) && (err.status === 409 || err.status === 404)) {
      void client.invalidateQueries({ queryKey: assetKey(env) })
    }
  }

  const nodes = data.isError ? EMPTY : (data.data ?? EMPTY)

  // 关键字和层级筛选：命中的节点连同它的上级一起保留，跨游标页构建完整父子树。
  const tree = useMemo(() => {
    const byId = new Map(nodes.map((n) => [n.id, n]))
    const kw = list.q.toLowerCase()
    const type = list.filters.type
    const hit = (n: MasterDataItem) =>
      (!kw || n.sourceName.toLowerCase().includes(kw) || n.code.toLowerCase().includes(kw)) &&
      (!type || n.sourceType === type)
    const keep = new Set<string>()
    for (const n of nodes) {
      if (!hit(n)) continue
      let cur: MasterDataItem | undefined = n
      while (cur && !keep.has(cur.id)) {
        keep.add(cur.id)
        cur = byId.get(cur.parentId)
      }
    }
    const rows = new Map<string, Row>()
    for (const n of nodes) if (keep.has(n.id)) rows.set(n.id, { ...n })
    const roots: Row[] = []
    for (const r of rows.values()) {
      const parent = rows.get(r.parentId)
      if (parent) (parent.children ??= []).push(r)
      else roots.push(r)
    }
    const sort = (xs: Row[]) => {
      xs.sort((a, b) => a.sourceName.localeCompare(b.sourceName, 'zh-CN'))
      for (const x of xs) if (x.children) sort(x.children)
    }
    sort(roots)
    return { roots, count: rows.size }
  }, [nodes, list.q, list.filters.type])

  const [expanded, setExpanded] = useState<string[]>([])
  useEffect(() => {
    // 数据到达或筛选变化时全部展开（层级只有三级）
    setExpanded(nodes.filter((n) => n.childCount > 0).map((n) => n.id))
  }, [nodes, list.q, list.filters.type])

  const columns = compact<Column<Row>>([
    {
      key: 'name',
      title: M.cols.name,
      ellipsis: true,
      render: (_, r) => {
        const refs = r.referenceCount
        if (!refs) return <span className="font-medium">{r.sourceName}</span>
        return (
          <span className={s.nodeName}>
            <span className="truncate font-medium" title={r.sourceName}>
              {r.sourceName}
            </span>
            <Tag>{M.refBadge(refs)}</Tag>
          </span>
        )
      },
    },
    {
      key: 'type',
      title: M.cols.type,
      width: 120,
      render: (_, r) => <KindTag kind={KINDS[r.sourceType]}>{M.types[r.sourceType]}</KindTag>,
    },
    {
      key: 'code',
      title: M.cols.code,
      width: 160,
      ellipsis: true,
      render: (_, r) => (r.code ? <Mono>{r.code}</Mono> : msg.common.empty),
    },
    {
      key: 'description',
      title: M.cols.description,
      width: 164,
      ellipsis: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    canWrite && {
      key: 'ops',
      title: M.cols.actions,
      width: 196,
      render: (_, r) => {
        const next = childLevel(r.sourceType)
        const kids = r.childCount,
          refs = r.referenceCount
        const builtin = r.appId === 'cmdb_system'
        const blocked = builtin || kids > 0 || refs > 0
        const reason = builtin
          ? M.builtin
          : kids > 0 && refs > 0
            ? M.deleteChildrenAndRefs(kids, refs)
            : kids > 0
              ? M.deleteChildren(kids)
              : M.deleteReferenced(refs)
        return (
          <RowActions
            actions={[
              !builtin && {
                key: 'edit',
                label: M.edit,
                onClick: () => setEditing({ mode: 'edit', node: r }),
              },
              next && {
                key: 'child',
                label: M.addChild,
                onClick: () => setEditing({ mode: 'child', parent: r }),
              },
              { key: 'copy', label: M.copy, onClick: () => setEditing({ mode: 'copy', node: r }) },
              {
                key: 'delete',
                label: M.delete,
                danger: true,
                disabled: blocked,
                disabledReason: reason,
                onClick: () =>
                  void confirmDelete({
                    title: M.deleteTitle(r.sourceName),
                    content: M.deleteBody,
                    name: r.sourceName,
                    okText: M.delete,
                    onOk: () => remove.mutateAsync(r.id, { onError: onRemoveError }),
                  }),
              },
            ]}
          />
        )
      },
    },
  ])

  return (
    <>
      <DataTable<Row>
        id="config.masterData"
        columns={columns}
        rowKey={(r) => r.id}
        data={data.data && !data.isError ? tree.roots : undefined}
        query={data}
        total={tree.count}
        expansion={{ children: (r) => r.children, expanded, onChange: setExpanded }}
        empty={{
          title: M.emptyTitle,
          description: M.emptyDesc,
          action: canWrite ? (
            <Button onClick={() => setEditing({ mode: 'new' })}>{M.create}</Button>
          ) : undefined,
        }}
        noMatch={list.filtered && { title: M.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav['config.masterdata']}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: M.search },
          filters: [
            {
              key: 'type',
              label: M.type,
              value: list.filters.type,
              onChange: (v) => list.setFilter('type', v),
              options: types,
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: data.dataUpdatedAt,
          onRefresh: () => void data.refetch(),
          refreshing: data.isFetching,
          actions: canWrite && (
            <Button onClick={() => setEditing({ mode: 'new' })}>
              <Plus aria-hidden />
              {M.create}
            </Button>
          ),
        }}
      />
      {editing && (
        <ConfirmProvider>
          <NodeModal env={env} editing={editing} nodes={nodes} onClose={close} />
        </ConfirmProvider>
      )}
    </>
  )
}

function NodeModal({
  env,
  editing,
  nodes,
  onClose,
}: {
  env: string
  editing: Editing
  nodes: MasterDataItem[]
  onClose: () => void
}) {
  const [form] = Form.useForm<MasterDataWriteRequest>()
  const { mode, node, parent } = editing
  const original = mode === 'edit' ? node : undefined
  const fixedType = mode === 'child' || mode === 'edit'
  const initial: MasterDataWriteRequest = parent
    ? { sourceType: childLevel(parent.sourceType) ?? 'region', sourceName: '', parentId: parent.id }
    : node
      ? {
          sourceType: node.sourceType,
          sourceName: mode === 'copy' ? node.sourceName + M.copySuffix : node.sourceName,
          parentId: node.parentId,
          code: mode === 'copy' ? '' : node.code,
          description: node.description,
        }
      : { sourceType: 'enterprise', sourceName: '' }

  const type = Form.useWatch('sourceType', form) ?? initial.sourceType
  const parentLevel = LEVELS[LEVELS.indexOf(type) - 1]
  const parents = nodes
    .filter((n) => n.sourceType === parentLevel)
    .map((n) => ({ value: n.id, label: n.sourceName }))

  const write = useCatalogSave({
    form,
    editable: [
      ...(!fixedType ? ['sourceType' as const] : []),
      ...(parentLevel && !parent ? ['parentId' as const] : []),
      'sourceName',
      'code',
      'description',
    ],
    save: (v) =>
      original
        ? masterDataApi.update(env, original.id, masterBody(v, original))
        : masterDataApi.create(env, masterBody(v)),
    expectedId: original?.id,
    queryKey: assetKey(env),
    success: M.saved,
    onClose,
  })

  const title = original
    ? M.formEdit(original.sourceName)
    : parent
      ? M.formChild(M.types[type], parent.sourceName)
      : M.formNew(M.types[type])
  const [resetParent, setResetParent] = useState(false)
  return (
    <FormModal open title={title} {...write.modal}>
      <Form
        initialValues={initial}
        {...write.formProps}
        onValuesChange={(changed: Partial<MasterDataWriteRequest>) => {
          write.formProps.onValuesChange(changed)
          if ('sourceType' in changed) {
            setResetParent(!!form.getFieldValue('parentId'))
            form.setFieldValue('parentId', '')
          } else if ('parentId' in changed) setResetParent(false)
        }}
      >
        <Form.Item
          name="sourceType"
          label={M.cols.type}
          required
          rules={[{ required: true, message: F.required.sourceType }]}
          extra={resetParent && !write.hasError('sourceType') ? F.resetParent : undefined}
        >
          <Select disabled={fixedType || undefined} options={types} />
        </Form.Item>
        {parentLevel && (
          <Form.Item name="parentId" label={M.parent}>
            <Select
              disabled={!!parent || undefined}
              searchable
              options={[{ value: '', label: F.noParent }, ...parents]}
              clearable
            />
          </Form.Item>
        )}
        <Form.Item
          name="sourceName"
          label={M.name}
          rules={[{ required: true, whitespace: true, message: M.nameRequired }]}
        >
          <Input maxLength={128} autoFocus onEnter={write.enter} />
        </Form.Item>
        <Form.Item name="code" label={M.code}>
          <Input maxLength={64} spellCheck={false} onEnter={write.enter} />
        </Form.Item>
        <Form.Item name="description" label={M.description}>
          <Textarea autoResize={{ minRows: 2, maxRows: 5 }} maxLength={512} />
        </Form.Item>
      </Form>
    </FormModal>
  )
}
