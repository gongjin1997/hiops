// 数据字典（docs/design/页面设计.md 7.10，P2）：左栏字典空间（平台、交付）和分类，右栏是选中分类的字典项。
// 平台空间的分类是 parentCode 为 0 的项，子项用 parentCode 指向分类编码；交付空间的子项用 parentId 指向分类。
// 高危脚本规则在平台空间的 script_risk_patterns 分类里维护，改动前提示影响范围。地址：config/dictionary?space=&category=
import { useMemo, useState } from 'react'
import { useSearchParams } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { useListState } from '@/lib/list'
import { useAction, errorText } from '@/lib/query/action'
import { configKeys, dictApi, useDictionary, type DictInput, type DictItem } from '../api'
import { useRequiredEnvId } from '@/lib/env'
import { compact, useDeleteConfirm } from '../util'
import { Workbook } from '../dictionary/Workbook'
import { useAccessState, check, type Access } from '../dictionary/access'
import { hierarchy } from '../dictionary/model'
import L from '../dictionary/messages.json'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  ForbiddenState,
  Form,
  FormDrawer,
  FormModal,
  Input,
  Mono,
  NameLink,
  Notice,
  NumberInput,
  PageLoading,
  RowActions,
  Segmented,
  SideList,
  SplitPanel,
  Tag,
  Textarea,
} from '@/kit'

const D = msg.config.dictionary
const RISK_CATEGORY = 'script_risk_patterns'

export function DictionaryPage() {
  const env = useRequiredEnvId()
  const [sp] = useSearchParams()
  const { loading, access: scope } = useAccessState(
    env,
    sp.get('space') === 'delivery' ? 'delivery' : 'platform',
  )
  if (loading) return <PageLoading />
  if (!scope) return <ForbiddenState />
  return (
    <ConfirmProvider key={scope.key}>
      <Directory scope={scope} />
    </ConfirmProvider>
  )
}

function Directory({ scope }: { scope: Access }) {
  const { env, space } = scope
  const [sp, setSp] = useSearchParams()
  const catId = sp.get('category') ?? ''
  const dict = useDictionary(scope)
  const list = useListState({ filterKeys: ['entry'] })
  const [catModal, setCatModal] = useState(false)
  const [itemDrawer, setItemDrawer] = useState<{ parent: string; item?: DictItem } | null>(null)
  const [exportError, setExportError] = useState('')
  const confirmDelete = useDeleteConfirm()
  const ready = dict.isSuccess && !dict.isFetching
  const canWrite = dict.isSuccess && scope.write

  const all = useMemo(
    () => (dict.isError ? [] : (dict.data?.items ?? [])),
    [dict.data, dict.isError],
  )
  const tree = useMemo(() => hierarchy(all), [all])
  const categories = tree.roots
  const category = catId ? all.find((c) => c.id === catId) : categories[0]
  const branch = tree.branch(category)
  const parent = branch[1]
  const children = useMemo(() => {
    if (!category) return []
    const kw = list.q.toLowerCase()
    return tree
      .children(category)
      .filter(
        (it) =>
          (!list.filters.entry || it.id === list.filters.entry) &&
          (!kw ||
            it.code.toLowerCase().includes(kw) ||
            it.name.toLowerCase().includes(kw) ||
            (it.value ?? '').toLowerCase().includes(kw)),
      )
  }, [tree, category, list.q, list.filters.entry])
  const countOf = (cat: DictItem) => tree.children(cat).length
  const locate = (id: string) => {
    const row = all.find((r) => r.id === id)
    if (!row) return
    const owner = tree.parent(row)
    setSp(
      (p) => {
        p.set('category', owner?.id ?? id)
        if (owner) p.set('entry', id)
        else p.delete('entry')
        p.delete('q')
        p.delete('page')
        return p
      },
      { replace: true },
    )
  }

  const setParam = (k: string, v: string | undefined) =>
    setSp(
      (p) => {
        if (v) p.set(k, v)
        else p.delete(k)
        if (k === 'space') p.delete('category')
        p.delete('entry')
        p.delete('q')
        p.delete('page')
        return p
      },
      { replace: true },
    )

  const remove = useAction(
    (id: string) => {
      check(scope, undefined, true)
      return dictApi.remove(env, id)
    },
    { success: D.deleted, invalidate: [configKeys.dictionary(env, space)], errorToast: false },
  )

  const columns = compact<Column<DictItem>>([
    {
      key: 'code',
      title: D.cols.code,
      width: 148,
      render: (_, r) =>
        countOf(r) && !branch.includes(r) ? (
          <NameLink onClick={() => setParam('category', r.id)}>
            <Mono>{r.code}</Mono> · {L.nested} {countOf(r)}
          </NameLink>
        ) : (
          <Mono>{r.code}</Mono>
        ),
    },
    { key: 'name', title: D.cols.name, width: 160, render: (_, r) => r.name || msg.common.empty },
    {
      key: 'value',
      title: D.cols.value,
      width: 160,
      render: (_, r) =>
        r.encrypted ? (
          <Tag>{msg.config.items.encrypted}</Tag>
        ) : r.value ? (
          <Mono>{r.value}</Mono>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'encrypted',
      title: L.fields.encrypted,
      width: 92,
      defaultHidden: true,
      render: (_, r) => (r.encrypted ? L.yes : L.no),
    },
    {
      key: 'description',
      title: D.cols.description,
      width: 160,
      defaultHidden: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'ext',
      title: D.cols.ext,
      width: 160,
      defaultHidden: true,
      render: (_, r) => {
        const ext = [r.extValue2, r.extValue3, r.extValue4].filter(Boolean)
        return ext.length ? <Mono>{ext.join(msg.common.listSep)}</Mono> : msg.common.empty
      },
    },
    {
      key: 'order',
      title: D.cols.order,
      width: 76,
      defaultHidden: true,
      render: (_, r) => r.orderNum ?? msg.common.empty,
    },
    canWrite && {
      key: 'ops',
      title: D.cols.actions,
      width: 128,
      render: (_, r) => (
        <RowActions
          actions={[
            {
              key: 'edit',
              label: msg.common.edit,
              onClick: () => setItemDrawer({ parent: category!.id, item: r }),
            },
            {
              key: 'delete',
              label: msg.common.delete,
              danger: true,
              disabled: countOf(r) > 0,
              disabledReason: D.deleteCategoryBlocked(countOf(r)),
              onClick: () =>
                void confirmDelete({
                  title: D.deleteTitle(r.code),
                  content: risk ? D.riskNotice + D.deleteBody : D.deleteBody,
                  name: r.code,
                  okText: msg.common.delete,
                  onOk: () => remove.mutateAsync(r.id),
                }),
            },
          ]}
        />
      ),
    },
  ])

  const risk = space === 'platform' && branch.some((c) => c.code === RISK_CATEGORY)
  const toolbarProps = {
    search:
      category && !list.filters.entry
        ? { value: list.q, onChange: list.setQ, placeholder: D.search, width: 180 }
        : undefined,
    filtered: list.filtered,
    onReset: list.reset,
    onRefresh: () => void dict.refetch(),
    refreshing: dict.isFetching,
    actions: (
      <div className="flex flex-wrap items-center gap-2">
        <Workbook
          access={scope}
          disabled={!ready}
          locate={locate}
          onExportError={setExportError}
          reload={async () => {
            const result = await dict.refetch({ throwOnError: true })
            return result.data?.items ?? []
          }}
        />
        {category && canWrite && (
          <Button onClick={() => setItemDrawer({ parent: category.id })}>
            <Plus aria-hidden />
            {D.createItem}
          </Button>
        )}
      </div>
    ),
  }
  const tableNotice =
    parent || risk || exportError ? (
      <div className="flex flex-col gap-2">
        {exportError && <Notice type="error">{exportError}</Notice>}
        {parent && (
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="outline" size="sm" onClick={() => setParam('category', parent.id)}>
              {L.back}
            </Button>
            <span>
              {L.current} · {category?.name || category?.code}
            </span>
          </div>
        )}
        {risk && <Notice type="warning">{D.riskNotice}</Notice>}
      </div>
    ) : undefined

  return (
    <>
      <SplitPanel
        side={
          <SideList
            label={D.categories}
            head={
              <Segmented
                block
                value={space}
                onChange={(v) => setParam('space', v === 'delivery' ? 'delivery' : undefined)}
                options={(['platform', 'delivery'] as const).map((k) => ({
                  value: k,
                  label: D.spaces[k],
                }))}
                aria-label={D.spaceLabel}
              />
            }
            groups={[
              {
                label: D.categories,
                items: categories.map((c) => {
                  const n = countOf(c)
                  return {
                    key: c.id,
                    label: c.name || c.code,
                    hint: c.name ? c.code : undefined,
                    count: n,
                    title: c.code,
                    menu: canWrite
                      ? [
                          {
                            key: 'delete',
                            label: D.deleteCategory,
                            danger: true,
                            disabled: n > 0,
                            disabledReason: D.deleteCategoryBlocked(n),
                            onClick: () =>
                              void confirmDelete({
                                title: D.deleteCategoryTitle(c.code),
                                content:
                                  space === 'platform' && c.code === RISK_CATEGORY
                                    ? D.riskNotice + D.deleteCategoryBody
                                    : D.deleteCategoryBody,
                                name: c.code,
                                okText: msg.common.delete,
                                onOk: () =>
                                  remove.mutateAsync(c.id).then(() => {
                                    if (scope.current()) setParam('category', undefined)
                                  }),
                              }),
                          },
                        ]
                      : undefined,
                  }
                }),
              },
            ]}
            selected={branch.at(-1)?.id}
            onSelect={(k) => setParam('category', k)}
            empty={dict.isLoading ? undefined : D.categoryEmpty}
            create={
              canWrite ? { label: D.createCategory, onClick: () => setCatModal(true) } : undefined
            }
          />
        }
      >
        {/* 刷新、空空间首次导入及回读失败均复用同一工具栏，避免卸载工作簿抽屉而丢失已提交的回执。 */}
        <DataTable<DictItem>
          id="config.dictionary.items"
          variant="bare"
          toolbar={toolbarProps}
          notice={tableNotice}
          columns={columns}
          rowKey={(r) => r.id}
          data={
            dict.isSuccess
              ? children.slice((list.page - 1) * list.pageSize, list.page * list.pageSize)
              : undefined
          }
          query={dict}
          total={children.length}
          page={list.page}
          pageSize={list.pageSize}
          onPageChange={(p, ps) => list.setPage(p, ps)}
          empty={
            category
              ? {
                  title: D.emptyTitle,
                  action: canWrite ? (
                    <Button
                      variant="outline"
                      onClick={() => setItemDrawer({ parent: category.id })}
                    >
                      {D.createItem}
                    </Button>
                  ) : undefined,
                }
              : {
                  title: catId ? L.missing : D.categoryEmpty,
                  action:
                    canWrite && !catId ? (
                      <Button variant="outline" onClick={() => setCatModal(true)}>
                        {D.createCategory}
                      </Button>
                    ) : undefined,
                }
          }
          noMatch={!!category && list.filtered && { title: D.noMatch, onClear: list.reset }}
          ariaLabel={category?.name || category?.code || D.categories}
        />
      </SplitPanel>
      {catModal && canWrite && (
        <CategoryModal
          access={scope}
          onClose={() => setCatModal(false)}
          onCreated={(c) => {
            if (scope.current()) {
              setCatModal(false)
              setParam('category', c.id)
            }
          }}
        />
      )}
      {itemDrawer && canWrite && category && itemDrawer.parent === category.id && (
        <ItemDrawer
          key={category.id}
          access={scope}
          category={category}
          item={itemDrawer.item}
          risk={risk}
          onClose={() => setItemDrawer(null)}
          onSaved={(row) => {
            setItemDrawer(null)
            if (!itemDrawer.item || list.filtered) locate(row.id)
          }}
        />
      )}
    </>
  )
}

function CategoryModal({
  access,
  onClose,
  onCreated,
}: {
  access: Access
  onClose: () => void
  onCreated: (c: DictItem) => void
}) {
  const { env, space } = access
  const [form] = Form.useForm<{ code: string; name: string; description?: string }>()
  const [dirty, setDirty] = useState(false)
  const save = useAction(
    (v: { code: string; name: string; description?: string }) => {
      check(access, undefined, true)
      return dictApi.create(env, {
        namespace: space,
        parentId: '0',
        parentCode: '0',
        type: space === 'delivery' ? 'text' : '',
        code: v.code.trim(),
        name: v.name.trim(),
        description: v.description?.trim() || undefined,
      })
    },
    {
      form,
      success: D.saved,
      invalidate: [configKeys.dictionary(env, space)],
      errorToast: false,
      onSuccess: onCreated,
    },
  )
  return (
    <FormModal
      open
      title={D.formCategory}
      onClose={onClose}
      onSubmit={() => form.submit()}
      submitting={save.isPending}
      submitText={msg.config.itemForm.create}
      error={save.error ? errorText(save.error) : undefined}
      dirty={dirty}
    >
      <Form form={form} onFinish={(v) => save.mutate(v)} onValuesChange={() => setDirty(true)}>
        <Form.Item
          name="code"
          label={D.code}
          rules={[{ required: true, whitespace: true, message: D.codeRequired }]}
        >
          <Input maxLength={128} autoFocus spellCheck={false} />
        </Form.Item>
        <Form.Item name="name" label={D.name} rules={[{ required: true, whitespace: true }]}>
          <Input maxLength={128} />
        </Form.Item>
        <Form.Item name="description" label={D.description}>
          <Textarea autoResize={{ minRows: 2, maxRows: 4 }} maxLength={512} />
        </Form.Item>
      </Form>
    </FormModal>
  )
}

interface ItemValues {
  code: string
  name?: string
  value?: string
  description?: string
  orderNum?: number
  extValue2?: string
  extValue3?: string
  extValue4?: string
}

function ItemDrawer({
  access,
  category,
  item,
  risk,
  onClose,
  onSaved,
}: {
  onSaved: (row: DictItem) => void
  access: Access
  category: DictItem
  item?: DictItem
  risk: boolean
  onClose: () => void
}) {
  const { env, space } = access
  const [form] = Form.useForm<ItemValues>()
  const [dirty, setDirty] = useState(false)
  const save = useAction(
    (v: ItemValues) => {
      check(access, undefined, true)
      const body: DictInput = {
        namespace: space,
        parentId: space === 'delivery' ? category.id : '0',
        parentCode: space === 'delivery' ? category.id : category.code,
        type: item?.type ?? (space === 'delivery' ? 'text' : ''),
        code: item?.code ?? v.code.trim(),
        name: (v.name ?? '').trim(),
        orderNum: v.orderNum ?? undefined,
        ...(!item?.encrypted && {
          value: v.value ?? '',
          description: v.description ?? '',
          extValue2: v.extValue2 ?? '',
          extValue3: v.extValue3 ?? '',
          extValue4: v.extValue4 ?? '',
        }),
      }
      return item ? dictApi.update(env, item.id, body) : dictApi.create(env, body)
    },
    {
      form,
      success: D.saved,
      invalidate: [configKeys.dictionary(env, space)],
      errorToast: false,
      onSuccess: (row) => {
        if (access.current()) onSaved(row)
      },
    },
  )
  return (
    <FormDrawer
      open
      title={item ? D.formEdit(item.code) : D.formItem}
      onClose={onClose}
      onSubmit={() => form.submit()}
      submitting={save.isPending}
      error={save.error ? errorText(save.error) : undefined}
      dirty={dirty}
    >
      {risk && <Notice type="warning">{D.riskNotice}</Notice>}
      <Form
        form={form}
        onFinish={(v) => save.mutate(v)}
        onValuesChange={() => setDirty(true)}
        initialValues={
          item
            ? {
                code: item.code,
                name: item.name,
                value: item.value,
                description: item.description,
                orderNum: item.orderNum,
                extValue2: item.extValue2,
                extValue3: item.extValue3,
                extValue4: item.extValue4,
              }
            : {}
        }
      >
        <div className="grid grid-cols-12 gap-x-6">
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item
              name="code"
              label={D.code}
              extra={item ? D.codeImmutable : undefined}
              rules={[{ required: true, whitespace: true, message: D.codeRequired }]}
            >
              <Input maxLength={512} autoFocus={!item} disabled={!!item} spellCheck={false} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item name="name" label={D.name}>
              <Input maxLength={512} autoFocus={!!item} />
            </Form.Item>
          </div>
        </div>
        {item?.encrypted ? (
          <Notice>{L.protected}</Notice>
        ) : (
          <>
            <Form.Item name="value" label={D.value}>
              <Textarea autoResize={{ minRows: 2, maxRows: 8 }} spellCheck={false} />
            </Form.Item>
            <Form.Item name="description" label={D.description}>
              <Textarea autoResize={{ minRows: 2, maxRows: 5 }} />
            </Form.Item>
          </>
        )}
        <div className="grid grid-cols-12 gap-x-6">
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item name="orderNum" label={D.orderNum}>
              <NumberInput min={0} max={100000} precision={0} />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            {!item?.encrypted && (
              <>
                <Form.Item name="extValue2" label={D.ext(2)}>
                  <Input />
                </Form.Item>
                <Form.Item name="extValue3" label={D.ext(3)}>
                  <Input />
                </Form.Item>
                <Form.Item name="extValue4" label={D.ext(4)}>
                  <Input />
                </Form.Item>
              </>
            )}
          </div>
        </div>
      </Form>
    </FormDrawer>
  )
}
