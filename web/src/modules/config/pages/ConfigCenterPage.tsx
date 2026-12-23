// 配置中心（docs/design/页面设计.md 7.10、F14、R1）：按标签分组的键值配置。
// 左栏标签列表；右栏是所选标签的键值表格（键等宽、值、敏感值只写不读、说明），新建和编辑是盖在列表上的对话框
// （config/items/new、config/items/{id}/edit，DESIGN.md 5.14）；支持“批量粘贴”（每行 键=值 解析进表格，保存前以 DiffViewer 脱敏展示差异并校验漂移与敏感替换确认），不提供整段代码编辑（D26）。
import { useEffect, useMemo, useRef, useState } from 'react'
import { useLocation } from '@/lib/router'
import { useQueryClient } from '@tanstack/react-query'

import { ClipboardPaste, Plus } from 'lucide-react'
import type { ConfigLabelCreateRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { DiffViewer } from '@/domain/Code/Code'
import { envApi, envHref } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { useListState } from '@/lib/list'
import { useAction, errorText } from '@/lib/query/action'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import {
  configApi,
  configKeys,
  useConfigItems,
  useConfigLabels,
  useDeployTargets,
  type ConfigItem,
} from '../api'
import { savedId, writeItem } from '../itemForm'
import { labelBody, useCatalogEditor, useCatalogSave } from '../catalogForms'
import F from '../catalogMessages.json'
import M from '../itemFormMessages.json'
import { compact, parseKeyValueLines, useDeleteConfirm, useEnvAccess, type ParsedKV } from '../util'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  ErrorState,
  ForbiddenState,
  Form,
  FormModal,
  Input,
  Mono,
  NameLink,
  Notice,
  PageLoading,
  Person,
  RowActions,
  Select,
  SideList,
  SplitPanel,
  Tag,
  Textarea,
  Time,
  TIME_WIDTH,
  toast,
  useConfirm,
  useOpenOverlay,
} from '@/kit'

const T = msg.config
const ALL_LABEL = '__all__'
const DEFAULT_LABEL = 'default'

export function ConfigCenterPage() {
  const { env, can, loading } = useEnvAccess()
  if (loading) return <PageLoading />
  if (!can('config.item:read')) return <ForbiddenState />
  const canWrite = can('config.item:write')
  return (
    <ConfirmProvider key={`${env}:${canWrite}`}>
      <ConfigCenterContent env={env} canWrite={canWrite} />
    </ConfirmProvider>
  )
}

function ConfigCenterContent({ env, canWrite }: { env: string; canWrite: boolean }) {
  const location = useLocation()
  const open = useOpenOverlay()
  const list = useListState({ filterKeys: ['label'] })
  const labels = useConfigLabels(env)
  const items = useConfigItems(env)
  const confirmDelete = useDeleteConfirm()
  const label = useCatalogEditor<true>(env, 'config.item:write')
  const paste = useCatalogEditor<true>(env, 'config.item:write')
  const selectedLabel = list.filters.label || ALL_LABEL

  const labelList = useMemo(
    () => (labels.isError ? [] : (labels.data?.items ?? [])),
    [labels.data, labels.isError],
  )
  const allItems = useMemo(
    () => (items.isError ? [] : (items.data?.items ?? [])),
    [items.data, items.isError],
  )

  const labelName = useMemo(() => {
    const m = new Map<string, string>()
    for (const l of labelList) m.set(l.id, l.name)
    return (id: string | undefined) =>
      !id || id === DEFAULT_LABEL ? T.items.defaultGroup : (m.get(id) ?? M.unknownLabel)
  }, [labelList])

  const countByLabel = useMemo(() => {
    const m = new Map<string, number>()
    for (const it of allItems) {
      const k = it.labelId || DEFAULT_LABEL
      m.set(k, (m.get(k) ?? 0) + 1)
    }
    return m
  }, [allItems])

  const rows = useMemo(() => {
    const q = list.q.toLowerCase()
    return allItems.filter((it) => {
      if (selectedLabel !== ALL_LABEL && (it.labelId || DEFAULT_LABEL) !== selectedLabel)
        return false
      if (!q) return true
      return it.key.toLowerCase().includes(q) || (it.description ?? '').toLowerCase().includes(q)
    })
  }, [allItems, selectedLabel, list.q])
  const paged = rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize)

  const removeItem = useAction((id: string) => configApi.deleteItem(env, id), {
    success: T.items.deleted,
    invalidate: [configKeys.items(env)],
    errorToast: false,
  })
  const removeLabel = useAction((id: string) => configApi.deleteLabel(env, id), {
    success: T.groups.deleted,
    invalidate: [configKeys.labels(env), configKeys.items(env)],
    errorToast: false,
    onSuccess: () => {
      if (selectedLabel && selectedLabel !== ALL_LABEL && selectedLabel !== DEFAULT_LABEL) {
        list.setFilter('label', undefined)
      }
    },
  })
  const activeLabelObj = labelList.find((l) => l.id === selectedLabel)
  const targetLabelId =
    selectedLabel !== ALL_LABEL && selectedLabel !== DEFAULT_LABEL ? selectedLabel : ''
  // 对话框盖在列表上；新建带上列表的查询参数，所选标签就是新配置项的标签
  const createItem = () =>
    open({ pathname: envHref(env, 'config/items/new'), search: location.search })
  const editItem = (r: ConfigItem) =>
    open(envHref(env, `config/items/${encodeURIComponent(r.id)}/edit`))

  const columns = compact<Column<ConfigItem>>([
    {
      key: 'key',
      title: T.items.cols.key,
      width: 176,
      ellipsis: true,
      render: (_, r) => (
        <NameLink to={envHref(env, `config/items/${encodeURIComponent(r.id)}`)}>
          <Mono>{r.key}</Mono>
        </NameLink>
      ),
    },
    selectedLabel === ALL_LABEL && {
      key: 'group',
      title: T.items.cols.group,
      width: 112,
      defaultHidden: true,
      render: (_, r) => labelName(r.labelId),
    },
    {
      // 值列不定宽，吃掉剩下的宽度；放不下的省略，悬停看全文（DESIGN.md 5.6）
      key: 'value',
      title: T.items.cols.value,
      render: (_, r) => {
        if (!r.sensitive) {
          return (
            <span title={r.value}>
              <Mono>{r.value || msg.common.empty}</Mono>
            </span>
          )
        }
        return (
          <div className="flex items-center gap-2">
            <Tag>{T.items.encrypted}</Tag>
            <span className="text-muted-foreground">
              {r.hasValue ? T.items.secretMask : T.items.noValue}
            </span>
          </div>
        )
      },
    },
    {
      key: 'description',
      title: T.groups.cols.description,
      width: 160,
      defaultHidden: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'updatedBy',
      title: T.items.cols.updatedBy,
      width: 116,
      defaultHidden: true,
      render: (_, r) => <Person name={formatActorName(r.updatedBy)} />,
    },
    {
      key: 'updatedAt',
      title: T.items.cols.updatedAt,
      width: TIME_WIDTH,
      defaultHidden: true,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    // 修订历史在详情里（键就是详情链接）；没有写权限时整列不显示（DESIGN.md 5.6）
    canWrite && {
      key: 'ops',
      title: T.items.cols.actions,
      width: 120,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: 'edit', label: T.common.edit, onClick: () => editItem(r) },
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

  if (items.error || labels.error)
    return (
      <ErrorState
        error={items.error || labels.error}
        onRetry={() => {
          void items.refetch()
          void labels.refetch()
        }}
      />
    )
  if (items.isLoading || labels.isLoading) return <PageLoading />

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
                  { key: ALL_LABEL, label: T.items.allGroups, count: allItems.length },
                  {
                    key: DEFAULT_LABEL,
                    label: T.items.defaultGroup,
                    count: countByLabel.get(DEFAULT_LABEL) ?? 0,
                  },
                  ...labelList.map((l) => ({
                    key: l.id,
                    label: l.name,
                    count: countByLabel.get(l.id) ?? 0,
                    title: l.description || l.name,
                    menu: canWrite
                      ? [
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
                      : undefined,
                  })),
                ],
              },
            ]}
            selected={selectedLabel}
            onSelect={(k) => list.setFilter('label', k === ALL_LABEL ? undefined : k)}
            create={
              label.allowed
                ? { label: T.groups.create, onClick: () => label.show(true) }
                : undefined
            }
          />
        }
      >
        <DataTable<ConfigItem>
          id="config.items"
          variant="bare"
          columns={columns}
          rowKey={(r) => r.id}
          data={items.data && !items.isError ? paged : undefined}
          query={items}
          total={rows.length}
          page={list.page}
          pageSize={list.pageSize}
          onPageChange={(p, ps) => list.setPage(p, ps)}
          empty={{
            title: T.items.emptyTitle,
            description: T.items.emptyDesc,
            action: canWrite ? <Button onClick={createItem}>{T.items.create}</Button> : undefined,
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
                <Button variant="outline" onClick={() => paste.show(true)}>
                  <ClipboardPaste aria-hidden />
                  {T.paste.action}
                </Button>
                <Button onClick={createItem}>
                  <Plus aria-hidden />
                  {T.items.create}
                </Button>
              </div>
            ),
          }}
        />
      </SplitPanel>
      {label.current && (
        <ConfirmProvider>
          <CreateLabelModal env={env} onClose={label.close} />
        </ConfirmProvider>
      )}
      {paste.current && (
        <ConfirmProvider>
          <BatchPasteModal
            key={targetLabelId}
            env={env}
            labelId={targetLabelId}
            labelName={activeLabelObj?.name ?? T.items.defaultGroup}
            existing={allItems.filter(
              (it) => (it.labelId || DEFAULT_LABEL) === (targetLabelId || DEFAULT_LABEL),
            )}
            onClose={paste.close}
          />
        </ConfirmProvider>
      )}
    </>
  )
}

function CreateLabelModal({ env, onClose }: { env: string; onClose: () => void }) {
  const [form] = Form.useForm<ConfigLabelCreateRequest>()
  const targets = useDeployTargets(env)
  const write = useCatalogSave({
    form,
    editable: ['name', 'environment', 'description'],
    save: (v) => configApi.createLabel(env, labelBody(v)),
    queryKey: configKeys.labels(env),
    success: T.groups.created,
    onClose,
  })
  return (
    <FormModal open title={T.groups.formTitle} submitText={T.itemForm.create} {...write.modal}>
      <Form {...write.formProps}>
        <Form.Item
          name="name"
          label={T.groups.name}
          rules={[{ required: true, whitespace: true, message: T.groups.nameRequired }]}
        >
          <Input maxLength={128} autoFocus onEnter={write.enter} />
        </Form.Item>
        <Form.Item
          name="environment"
          label={T.groups.environment}
          extra={
            write.hasError('environment')
              ? undefined
              : targets.error
                ? F.targetError
                : T.groups.environmentHint
          }
        >
          <Select
            clearable
            loading={targets.isLoading}
            options={(targets.data?.environments ?? []).flatMap((t) =>
              typeof t.slug === 'string' && t.slug
                ? [{ value: t.slug, label: t.name || t.slug }]
                : [],
            )}
          />
        </Form.Item>
        <Form.Item name="description" label={T.groups.description}>
          <Textarea autoResize={{ minRows: 2, maxRows: 4 }} maxLength={512} />
        </Form.Item>
      </Form>
    </FormModal>
  )
}

function itemFingerprint(it: ConfigItem) {
  return JSON.stringify([
    it.id,
    it.revision,
    it.labelId || DEFAULT_LABEL,
    it.sensitive,
    it.hasValue,
    it.sensitive ? '' : it.value,
    it.description ?? '',
    it.updatedAt ?? '',
  ])
}

function BatchPasteModal({
  env,
  labelId,
  labelName,
  existing,
  onClose,
}: {
  env: string
  labelId: string
  labelName: string
  existing: ConfigItem[]
  onClose: () => void
}) {
  const client = useQueryClient()
  const confirm = useConfirm()
  const [baseline] = useState<ConfigItem[]>(() => existing)
  const [raw, setRaw] = useState('')
  const [step, setStep] = useState<'input' | 'diff'>('input')
  const [busy, setBusy] = useState(false)
  const [submitError, setSubmitError] = useState<string>()
  const [blocked, setBlocked] = useState(false)
  const mounted = useRef(true)
  const controller = useRef<AbortController | null>(null)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      controller.current?.abort()
    }
  }, [])

  const parsed = useMemo(() => parseKeyValueLines(raw), [raw])
  const byKey = useMemo(() => new Map(baseline.map((e) => [e.key, e])), [baseline])

  const plan = useMemo(() => {
    const adds: ParsedKV[] = []
    const updates: { item: ConfigItem; value: string; replacesSecret: boolean }[] = []
    const keptSecrets: ConfigItem[] = []
    for (const e of parsed.entries) {
      const hit = byKey.get(e.key)
      if (!hit) {
        adds.push(e)
      } else if (hit.sensitive) {
        if (e.value === '') keptSecrets.push(hit)
        else updates.push({ item: hit, value: e.value, replacesSecret: true })
      } else if (hit.value !== e.value) {
        updates.push({ item: hit, value: e.value, replacesSecret: false })
      }
    }
    const sensitiveCount = updates.filter((u) => u.replacesSecret).length
    return { adds, updates, keptSecrets, sensitiveCount }
  }, [parsed.entries, byKey])

  const beforeText = useMemo(() => {
    return parsed.entries
      .map((e) => {
        const hit = byKey.get(e.key)
        if (!hit) return ''
        return `${e.key}=${hit.sensitive ? T.items.secretMask : hit.value}`
      })
      .filter(Boolean)
      .join('\n')
  }, [parsed.entries, byKey])

  // 敏感配置项在预览差异中绝不回显明文值。
  const afterText = useMemo(
    () =>
      parsed.entries
        .map((e) => {
          const hit = byKey.get(e.key)
          if (hit?.sensitive) {
            return `${e.key}=${e.value === '' ? T.items.secretMask : T.paste.secretWillReplace}`
          }
          return `${e.key}=${e.value}`
        })
        .join('\n'),
    [parsed.entries, byKey],
  )

  const canPreview = parsed.entries.length > 0 && parsed.badLines.length === 0
  const totalChanges = plan.adds.length + plan.updates.length

  const applyChanges = async () => {
    if (blocked || busy || totalChanges === 0) return
    if (plan.sensitiveCount > 0) {
      const ok = await confirm({
        title: T.paste.sensitiveConfirmTitle(plan.sensitiveCount),
        content: T.paste.sensitiveConfirmBody,
        warning: true,
        okText: T.paste.sensitiveConfirmOk,
      })
      if (!ok || !mounted.current) return
    }

    const ac = new AbortController()
    controller.current = ac
    setBusy(true)
    setSubmitError(undefined)
    let writtenAdds = 0
    let writtenUpdates = 0
    let writing = false
    try {
      // 写入前核对最新列表，避免用旧快照静默覆盖他人修订。
      const latest = await api.get<{ items: ConfigItem[] }>(envApi(env, '/config-center/items'), {
        signal: ac.signal,
      })
      if (!mounted.current) return
      const targetBucket = labelId || DEFAULT_LABEL
      if (plan.adds.length && latest.items.length >= 200) {
        setSubmitError(T.paste.incomplete)
        return
      }
      const liveByKey = new Map(
        (latest.items ?? [])
          .filter((it) => (it.labelId || DEFAULT_LABEL) === targetBucket)
          .map((it) => [it.key, it]),
      )
      const drifted =
        plan.adds.some((a) => liveByKey.has(a.key)) ||
        plan.updates.some((u) => {
          const live = liveByKey.get(u.item.key)
          return !live || itemFingerprint(live) !== itemFingerprint(u.item)
        })
      if (drifted) {
        void client.invalidateQueries({ queryKey: configKeys.items(env) })
        setBlocked(true)
        setSubmitError(T.paste.conflict)
        return
      }

      for (const a of plan.adds) {
        if (ac.signal.aborted) return
        const body = {
          labelId,
          key: a.key,
          value: a.value,
          secretValue: '',
          sensitive: false,
          description: '',
        }
        writing = true
        const row = await writeItem(env, undefined, body, undefined, ac.signal)
        if (!savedId(row, body)) throw new Error(M.uncertain)
        writtenAdds += 1
      }
      for (const u of plan.updates) {
        if (ac.signal.aborted) return
        const body = {
          labelId: u.item.labelId ?? labelId,
          key: u.item.key,
          sensitive: u.item.sensitive,
          value: u.item.sensitive ? '' : u.value,
          secretValue: u.item.sensitive ? u.value : '',
          description: u.item.description ?? '',
        }
        writing = true
        const row = await writeItem(env, u.item.id, body, u.item.revision, ac.signal)
        if (!savedId(row, body, u.item.id)) throw new Error(M.uncertain)
        writtenUpdates += 1
      }
      await client.invalidateQueries({ queryKey: configKeys.items(env) })
      if (!mounted.current) return
      void toast.success(T.paste.applied(writtenAdds, writtenUpdates))
      onClose()
    } catch (err) {
      if (!mounted.current || ac.signal.aborted) return
      if (writing) void client.invalidateQueries({ queryKey: configKeys.items(env) })
      const partial = writtenAdds + writtenUpdates > 0
      const conflict = isApiError(err) && err.status === 409
      const denied = isApiError(err) && [401, 403].includes(err.status)
      const unknown = writing && (!isApiError(err) || err.status >= 500 || err.status < 400)
      setBlocked(partial || conflict || denied || unknown)
      const reason = denied
        ? M.denied
        : conflict
          ? T.paste.conflict
          : unknown
            ? M.uncertain
            : errorText(err)
      setSubmitError(
        partial ? `${T.paste.partialSaved(writtenAdds, writtenUpdates)} ${reason}` : reason,
      )
    } finally {
      if (controller.current === ac) controller.current = null
      if (mounted.current) setBusy(false)
    }
  }

  return (
    <FormModal
      open
      width={800}
      title={T.paste.title(labelName)}
      onClose={() => {
        if (!busy) onClose()
      }}
      onSubmit={() => {
        if (step === 'input') {
          if (canPreview) {
            setSubmitError(undefined)
            setStep('diff')
          } else setSubmitError(T.paste.required)
        } else if (totalChanges > 0) {
          void applyChanges()
        } else {
          onClose()
        }
      }}
      submitting={busy}
      readOnly={blocked}
      submitText={step === 'input' ? T.paste.preview : T.paste.confirm(totalChanges)}
      error={submitError}
      dirty={!blocked && raw.trim().length > 0}
    >
      <div className="flex flex-col gap-3">
        {step === 'input' ? (
          <>
            <Notice type="info">{T.paste.hint}</Notice>
            <Textarea
              aria-label={T.paste.action}
              value={raw}
              onChange={(e) => {
                setRaw(e.target.value)
                setSubmitError(undefined)
              }}
              rows={10}
              placeholder={T.paste.placeholder}
              spellCheck={false}
            />
            {parsed.badLines.length > 0 && (
              <Notice type="warning">{T.paste.badLines(parsed.badLines.join(', '))}</Notice>
            )}
          </>
        ) : (
          <>
            <div className="flex flex-wrap items-center gap-3">
              <Notice type="info">
                {totalChanges > 0
                  ? T.paste.summary(plan.adds.length, plan.updates.length)
                  : T.paste.noChanges}
                {plan.keptSecrets.length > 0
                  ? ` ${T.paste.secretKept(plan.keptSecrets.length)}`
                  : ''}
              </Notice>
              <Button
                variant="outline"
                onClick={() => {
                  setStep('input')
                  setSubmitError(undefined)
                }}
                disabled={busy || blocked}
              >
                {T.paste.backEdit}
              </Button>
            </div>
            {plan.sensitiveCount > 0 && (
              <Notice type="warning">{T.paste.sensitiveWarn(plan.sensitiveCount)}</Notice>
            )}
            <DiffViewer before={beforeText} after={afterText} language="text" />
          </>
        )}
      </div>
    </FormModal>
  )
}
