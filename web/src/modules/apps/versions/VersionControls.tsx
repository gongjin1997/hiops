import { useState } from 'react'

import { msg } from '@/i18n'
import { formatActorName } from '@/lib/format'
import { errorText } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { exportTemplate } from '../api'
import { product, validVersion, type TemplateVersion, type useVersions } from './requests'
import L from './messages.json'
import {
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  Form,
  FormModal,
  Input,
  Mono,
  Notice,
  Person,
  RowActions,
  rowExpansion,
  Select,
  Tag,
  Textarea,
  Time,
  TIME_WIDTH,
} from '@/kit'

type Versions = ReturnType<typeof useVersions>
const T = msg.apps.templates
/** 模板版本下拉。放在卡片头、页签栏里时按内容定宽（block 不写）；放在表单字段里写 block，和别的输入框一样撑满所在的列。 */
export function VersionSelect({
  list,
  version,
  onChange,
  label,
  disabled,
  frozen,
  block,
}: {
  list: Versions
  version?: string
  onChange: (version: string) => void
  label?: string
  disabled?: boolean
  frozen?: boolean
  block?: boolean
}) {
  const options = (list.data?.items ?? []).map((item) => ({
    value: item.version,
    label: item.version + (item.current ? ' · ' + L.current : ''),
  }))
  return (
    <Select
      aria-label={label ?? L.select}
      className={block ? 'tabular-nums' : 'min-w-[10rem] max-w-[14rem] tabular-nums'}
      loading={list.isFetching}
      placeholder={frozen ? version + ' · ' + L.pinned : list.isFetching ? L.loading : L.select}
      emptyText={L.empty}
      disabled={disabled || list.isError}
      value={!frozen && options.some((o) => o.value === version) ? version : undefined}
      onChange={onChange}
      searchable
      options={options}
    />
  )
}

export async function downloadVersion(env: string, id: string, version: string, revision: string) {
  if (!version || !revision) throw new Error(L.unverified)
  const res = await exportTemplate(env, id, { version, revision })
  if (
    res.template?.id !== id ||
    res.template.version !== version ||
    res.template.revision !== revision
  )
    throw new Error(L.unavailable)
  const blob = new Blob([JSON.stringify(res, null, 2)], { type: 'application/json;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = res.template.name + '-' + version + '.json'
  a.click()
  URL.revokeObjectURL(url)
}

/** 删除禁用的原因：当前版本、产品版本、被运行组引用的版本不能删（页面设计「部署模板」）。 */
export function deleteBlocked(r: TemplateVersion) {
  if (r.current) return L.deleteCurrent
  if (product(r)) return L.deleteProduct
  if (r.runGroups?.length)
    return (
      L.deleteReferenced +
      r.runGroups
        .map((g) => [g.name || L.group, g.version].filter(Boolean).join(' '))
        .join(msg.common.listSep)
    )
  return undefined
}

export function VersionTable({
  list,
  onView,
  onExport,
  onDelete,
}: {
  list: Versions
  onView: (version: string) => void
  onExport: (row: TemplateVersion) => void
  onDelete?: (row: TemplateVersion) => void
}) {
  const groups = (row: TemplateVersion) =>
    row.runGroups
      ?.map((g) => [g.name || L.group, g.version].filter(Boolean).join(' · '))
      .join(msg.common.listSep) || msg.common.empty
  const expansion = rowExpansion<TemplateVersion>({
    show: L.showDetails,
    hide: L.hideDetails,
    name: (r) => r.version,
    render: (r) => (
      <DescriptionList
        columns={2}
        items={[
          { label: T.cols.source, value: product(r) ? T.sourceVersion : T.sourceLocal },
          { label: L.revision, value: <CopyText value={r.revision} head={12} /> },
          {
            label: msg.apps.editor.description,
            value: r.description || msg.common.empty,
            span: 'all',
          },
          { label: L.groups, value: groups(r), span: 'all' },
        ]}
      />
    ),
  })
  const columns: Column<TemplateVersion>[] = [
    {
      key: 'name',
      title: L.title,
      width: 128,
      render: (_, r) => (
        <div className="flex items-center gap-2">
          <span className="min-w-0 truncate" title={r.version}>
            <Mono>{r.version}</Mono>
          </span>
          {r.current && <Tag>{L.current}</Tag>}
        </div>
      ),
    },
    {
      key: 'description',
      title: msg.apps.editor.description,
      width: 96,
      ellipsis: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'steps',
      title: T.cols.steps,
      width: 72,
      align: 'right',
      render: (_, r) => r.stepCount ?? msg.common.empty,
    },
    {
      key: 'count',
      title: L.count,
      width: 84,
      align: 'right',
      render: (_, r) => r.deployCount ?? msg.common.empty,
    },
    { key: 'groups', title: L.groups, width: 120, ellipsis: true, render: (_, r) => groups(r) },
    {
      key: 'by',
      title: L.by,
      width: 96,
      ellipsis: true,
      render: (_, r) => (
        <span title={formatActorName(r.updatedBy)}>
          <Person name={formatActorName(r.updatedBy)} />
        </span>
      ),
    },
    {
      key: 'time',
      title: T.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: T.cols.actions,
      width: onDelete ? 164 : 112,
      render: (_, r) => {
        const blocked = deleteBlocked(r)
        const remove = {
          key: 'delete',
          label: L.delete,
          danger: true,
          onClick: () => onDelete?.(r),
        }
        return (
          <RowActions
            actions={[
              { key: 'view', label: L.view, onClick: () => onView(r.version) },
              { key: 'export', label: T.export, onClick: () => onExport(r) },
              onDelete &&
                (blocked ? { ...remove, disabled: true, disabledReason: blocked } : remove),
            ]}
          />
        )
      },
    },
  ]
  return (
    <DataTable
      variant="inset"
      columns={columns}
      expansion={expansion}
      data={list.data?.items}
      query={list}
      rowKey={(r) => r.version}
      empty={{ title: L.empty }}
    />
  )
}

export type VersionFields = { version: string; description: string }
/** 另存为新版本：模板和运行组共用，只用版本表查重名 */
export function VersionDialog({
  description,
  previous,
  list,
  error,
  pending,
  onClose,
  onSubmit,
  onEdit,
  info = L.branchInfo,
}: {
  previous?: VersionFields
  onEdit: () => void
  info?: string
  description: string
  list: { data?: { items: { version: string }[] } }
  error: unknown
  pending: boolean
  onClose: () => void
  onSubmit: (value: VersionFields) => void
}) {
  const [form] = Form.useForm<VersionFields>()
  const [dirty, setDirty] = useState(false)
  const field = isApiError(error) && error.fieldErrors.find((f) => f.field === 'version')
  const duplicate =
    isApiError(error) && error.status === 409 && error.message.includes(L.duplicateCode)
  const issue = field ? field.message : duplicate ? errorText(error) : undefined
  return (
    <FormModal
      open
      title={L.branch}
      onClose={onClose}
      onSubmit={() => form.submit()}
      dirty={dirty}
      submitText={L.branchSubmit}
      submitting={pending}
      error={error && !issue ? errorText(error) : undefined}
    >
      <div className="flex flex-col gap-4">
        <Notice>{info}</Notice>
        <Form
          form={form}
          initialValues={previous ?? { description }}
          disabled={pending}
          onValuesChange={() => {
            setDirty(true)
            onEdit()
          }}
          onFinish={onSubmit}
        >
          <Form.Item
            name="version"
            label={L.branchName}
            help={issue}
            validateStatus={issue ? 'error' : undefined}
            rules={[
              {
                required: true,
                validator: (_, v?: string) => {
                  if (!v || !validVersion(v)) return Promise.reject(new Error(L.invalid))
                  if (list.data?.items.some((row) => row.version === v))
                    return Promise.reject(new Error(L.duplicate))
                  return Promise.resolve()
                },
              },
            ]}
          >
            <Input autoFocus />
          </Form.Item>
          <Form.Item name="description" label={msg.apps.editor.description}>
            <Textarea rows={3} />
          </Form.Item>
        </Form>
      </div>
    </FormModal>
  )
}
