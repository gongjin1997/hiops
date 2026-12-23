// 基础数据（docs/design/页面设计.md 7.10，P1）：企业 › 区域 › 安全域的树形表格，是这三级数据的唯一来源，主机和区域规则直接引用。
// 行操作：编辑在第一位，企业和区域接着是新增下级，其余（复制、删除）在“更多”里；有下级时不能删，说明下级数。
import { useEffect, useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { Plus } from 'lucide-react'
import type { MasterDataWriteRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { labelOf } from '@/lib/status'
import { configKeys, masterDataApi, useMasterData, type MasterDataNode } from '../api'
import { catalogRow, masterBody, useCatalogEditor, useCatalogSave } from '../catalogForms'
import F from '../catalogMessages.json'
import { compact, useDeleteConfirm, useEnvAccess } from '../util'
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
  Mono,
  PageLoading,
  RowActions,
  Select,
  StatusTag,
  Tag,
  Textarea,
  Tooltip,
} from '@/kit'

const M = msg.config.masterData
const LEVELS = ['enterprise', 'region', 'security_domain'] as const

function isRootParent(parentId: string | undefined) {
  const v = (parentId ?? '').trim().toLowerCase()
  return !v || v === '0' || v === 'default'
}

function refCountOf(n: MasterDataNode): number {
  return Math.max(n.referenceCount ?? 0, (n.hostCount ?? 0) + (n.ruleCount ?? 0))
}

/** 历史数据的类型写法不统一（tenant、security_area……），归一到三级。 */
function levelOf(t: string): (typeof LEVELS)[number] | '' {
  const v = t.toLowerCase()
  if (v === 'enterprise' || v === 'tenant' || v === 'company') return 'enterprise'
  if (v === 'region') return 'region'
  if (v === 'security_domain' || v === 'security_area' || v === 'security_zone')
    return 'security_domain'
  return ''
}
const typeLabel = (t: string) => labelOf(M.types, levelOf(t) || t, 'config.masterType')
const childLevel = (t: string) => {
  const i = LEVELS.indexOf(levelOf(t) as (typeof LEVELS)[number])
  return i >= 0 && i < LEVELS.length - 1 ? LEVELS[i + 1] : undefined
}

type CatalogNode = ReturnType<typeof catalogRow>
interface Row extends CatalogNode {
  children?: Row[]
}

type Editing = { mode: 'new' | 'edit' | 'child' | 'copy'; node?: CatalogNode; parent?: CatalogNode }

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
    invalidate: [configKeys.masterData(env)],
    errorToast: false,
  })

  const onRemoveError = (err: unknown) => {
    if (isApiError(err) && (err.status === 409 || err.status === 404)) {
      void client.invalidateQueries({ queryKey: configKeys.masterData(env) })
    }
  }

  const nodes = useMemo(
    () => (data.isError ? [] : (data.data?.items ?? []).map(catalogRow)),
    [data.data, data.isError],
  )
  const byRef = useMemo(() => {
    const m = new Map<string, CatalogNode>()
    for (const n of nodes) {
      if (n.id) m.set(n.id, n)
      const src = typeof n.sourceId === 'string' ? n.sourceId.trim() : ''
      if (src && !m.has(src)) m.set(src, n)
    }
    return m
  }, [nodes])

  const resolvedParentId = useMemo(() => {
    const m = new Map<string, string>()
    for (const n of nodes) {
      if (n.orphan || isRootParent(n.parentId)) continue
      const parent = byRef.get(n.parentId.trim())
      if (parent && parent.id !== n.id) m.set(n.id, parent.id)
    }
    // 旧数据中闭环没有根。切断一条展示边，保留所有节点及服务端的子节点计数。
    const visited = new Set<string>()
    for (const n of nodes) {
      const path = new Set<string>()
      let id: string | undefined = n.id
      while (id && !visited.has(id)) {
        path.add(id)
        visited.add(id)
        const parent: string | undefined = m.get(id)
        if (parent && path.has(parent)) m.delete(id)
        id = parent
      }
    }
    return m
  }, [nodes, byRef])

  const childCount = useMemo(() => {
    const m = new Map<string, number>()
    for (const pid of resolvedParentId.values()) {
      m.set(pid, (m.get(pid) ?? 0) + 1)
    }
    return m
  }, [resolvedParentId])

  // 关键字和层级筛选：命中的节点连同它的上级一起保留，跨游标页构建完整父子树。
  const tree = useMemo(() => {
    const byId = new Map(nodes.map((n) => [n.id, n]))
    const kw = list.q.toLowerCase()
    const type = list.filters.type
    const hit = (n: MasterDataNode) =>
      (!kw ||
        n.sourceName.toLowerCase().includes(kw) ||
        (n.code ?? '').toLowerCase().includes(kw)) &&
      (!type || levelOf(n.sourceType) === type)
    const keep = new Set<string>()
    for (const n of nodes) {
      if (!hit(n)) continue
      let cur: MasterDataNode | undefined = n
      while (cur && !keep.has(cur.id)) {
        keep.add(cur.id)
        const pid = resolvedParentId.get(cur.id)
        cur = pid ? byId.get(pid) : undefined
      }
    }
    const rows = new Map<string, Row>()
    for (const n of nodes) if (keep.has(n.id)) rows.set(n.id, { ...n })
    const roots: Row[] = []
    for (const r of rows.values()) {
      const pid = resolvedParentId.get(r.id)
      const parent = pid ? rows.get(pid) : undefined
      if (parent) (parent.children ??= []).push(r)
      else roots.push(r)
    }
    const sort = (xs: Row[]) => {
      xs.sort((a, b) => a.sourceName.localeCompare(b.sourceName, 'zh-CN'))
      for (const x of xs) if (x.children) sort(x.children)
    }
    sort(roots)
    return { roots, count: rows.size }
  }, [nodes, resolvedParentId, list.q, list.filters.type])

  const [expanded, setExpanded] = useState<string[]>([])
  useEffect(() => {
    // 数据到达或筛选变化时全部展开（层级只有三级）
    setExpanded(nodes.filter((n) => childCount.has(n.id)).map((n) => n.id))
  }, [nodes, childCount, list.q, list.filters.type])

  const columns = compact<Column<Row>>([
    {
      key: 'name',
      title: M.cols.name,
      ellipsis: true,
      render: (_, r) => {
        const refs = refCountOf(r)
        if (!r.orphan && refs === 0) return <span className="font-semibold">{r.sourceName}</span>
        return (
          <span className={s.nodeName}>
            <span className="truncate font-semibold" title={r.sourceName}>
              {r.sourceName}
            </span>
            {r.orphan && (
              <Tooltip content={r.orphanReason || M.orphanFallback}>
                <StatusTag tone="warning" icon={false}>
                  {M.orphan}
                </StatusTag>
              </Tooltip>
            )}
            {refs > 0 && <Tag>{M.refBadge(refs)}</Tag>}
          </span>
        )
      },
    },
    {
      key: 'type',
      title: M.cols.type,
      width: 120,
      render: (_, r) => <Tag>{typeLabel(r.sourceType)}</Tag>,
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
        const kids = Math.max(
          childCount.get(r.id) ?? 0,
          typeof r.childCount === 'number' && r.childCount > 0 ? r.childCount : 0,
        )
        const refs = refCountOf(r)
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
              { key: 'edit', label: M.edit, onClick: () => setEditing({ mode: 'edit', node: r }) },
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
              options: LEVELS.map((l) => ({ value: l, label: M.types[l] })),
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
  nodes: CatalogNode[]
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
  const parentLevel = LEVELS[LEVELS.indexOf(levelOf(type) as (typeof LEVELS)[number]) - 1]
  const keptParent =
    node && type === node.sourceType && !isRootParent(node.parentId) ? node.parentId : ''
  const showParent = !!parentLevel || !!keptParent
  const types = LEVELS.map((l) => ({
    value: node && levelOf(node.sourceType) === l ? node.sourceType : l,
    label: M.types[l],
  }))
  if (node && !levelOf(node.sourceType)) {
    types.push({ value: node.sourceType, label: typeLabel(node.sourceType) })
  }
  const parents = nodes
    .filter((n) => n.id !== original?.id && parentLevel && levelOf(n.sourceType) === parentLevel)
    .map((n) => ({ value: n.id, label: n.sourceName }))
  if (keptParent && !parents.some((p) => p.value === keptParent)) {
    parents.push({
      value: keptParent,
      label:
        nodes.find((n) => n.id === keptParent || n.sourceId === keptParent)?.sourceName ||
        F.currentParent,
    })
  }

  const write = useCatalogSave({
    form,
    editable: [
      ...(!fixedType ? ['sourceType' as const] : []),
      ...(showParent && !parent ? ['parentId' as const] : []),
      'sourceName',
      'code',
      'description',
    ],
    save: (v) =>
      original
        ? masterDataApi.update(env, original.id, masterBody(v, original))
        : masterDataApi.create(env, masterBody(v)),
    invalidOriginal: node?.malformed,
    expectedId: original?.id,
    queryKey: configKeys.masterData(env),
    success: M.saved,
    onClose,
  })

  const title = original
    ? M.formEdit(original.sourceName)
    : parent
      ? M.formChild(typeLabel(type), parent.sourceName)
      : M.formNew(typeLabel(type))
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
        {showParent && (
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
