// 配置项表单（DESIGN.md「表单」「弹出层」、页面设计「配置中心」）：只有 5 个字段，用对话框，不用整页。
// 字段依次是键（必填，打开时焦点在这里，由 FormModal 放）、标签、敏感、值、说明；敏感放在值前面，因为它决定值用哪种输入框。
// 地址 config/items/new、config/items/{id}/edit 盖在打开它的页面上（列表或详情）；关闭和保存成功都回到来处。
// 直接打开地址的，新建下面是列表，编辑下面是详情；关闭换成那一页，保存成功到详情。
// 每个环境、主体和对象有独立的草稿与提交生命周期（useItemSave）；对话框不写面包屑，位置由下面的页面说明。
import { useState, type KeyboardEvent, type ReactNode } from 'react'
import { useLocation, useNavigate, useParams, useSearchParams } from '@/lib/router'
import { useQuery } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { useMe, useNavigation } from '@/lib/auth'
import { envApi, envHref, useRequiredEnvId } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { configKeys, type ConfigLabel, type ConfigItemRevision } from '../api'
import { readItem, keyError, trim, type Draft } from '../itemForm'
import M from '../itemFormMessages.json'
import { itemScope, useItemSave } from '../useItemSave'
import {
  Button,
  ConfirmProvider,
  DescriptionList,
  Form,
  FormModal,
  Hint,
  Input,
  internalError,
  Loading,
  Mono,
  Notice,
  SectionTitle,
  Select,
  Switch,
  Textarea,
  useCloseOverlay,
} from '@/kit'

const T = msg.config
const F = T.itemForm
type Context = { scope: string; env: string; id?: string; canRead: boolean }

/** 关闭：回到打开它的页面；直接打开地址的换成下面那一页（新建是列表，编辑是详情）。 */
function useClose() {
  const env = useRequiredEnvId()
  const { id } = useParams()
  const { search } = useLocation()
  return useCloseOverlay(
    envHref(env, id ? 'config/items/' + encodeURIComponent(id) : 'config/items' + search),
  )
}

/** 还不能显示表单时（读取中、无权、读取失败、对象不存在）的对话框：只有关闭。 */
function Placeholder({ title, children }: { title: string; children: ReactNode }) {
  const close = useClose()
  return (
    <FormModal open readOnly title={title} onClose={close} onSubmit={close}>
      {children}
    </FormModal>
  )
}

export function ConfigItemFormPage() {
  const { id } = useParams()
  const env = useRequiredEnvId()
  const me = useMe()
  const nav = useNavigation(env)
  const scope = itemScope(env, id, me.data, nav.data)
  const title = id ? T.itemDetail.edit : F.newTitle
  if (me.isLoading || nav.isLoading)
    return (
      <Placeholder title={title}>
        <Loading label={msg.common.loading} />
      </Placeholder>
    )
  if (!scope || nav.error || me.error)
    return (
      <Placeholder title={title}>
        <Notice type="warning">{M.denied}</Notice>
      </Placeholder>
    )
  const context = {
    scope,
    env,
    id,
    canRead: nav.data?.permissions.includes('config.item:read') === true,
  }
  return (
    <ConfirmProvider key={scope}>
      {id ? <EditItem {...context} id={id} /> : <ItemForm {...context} />}
    </ConfirmProvider>
  )
}

function EditItem(props: Context & { id: string }) {
  const { env, id, scope } = props
  const title = T.itemDetail.edit
  // 列表查询使用 keepPreviousData，不能将过渡期间的旧列表当作当前对象的编辑初值。
  const query = useQuery({
    queryKey: [...configKeys.item(env, id), 'edit', scope],
    queryFn: ({ signal }) => readItem(env, id, signal),
    gcTime: 0,
    refetchOnMount: 'always',
  })
  if (query.isLoading || !query.isFetchedAfterMount)
    return (
      <Placeholder title={title}>
        <Loading label={msg.common.loading} />
      </Placeholder>
    )
  if (isApiError(query.error) && [401, 403].includes(query.error.status))
    return (
      <Placeholder title={title}>
        <Notice type="warning">{M.denied}</Notice>
      </Placeholder>
    )
  if (query.error && !query.data) {
    const problem = internalError(query.error)
    return (
      <Placeholder title={title}>
        <Notice
          type="error"
          action={
            <Button variant="outline" onClick={() => void query.refetch()}>
              {msg.common.retry}
            </Button>
          }
        >
          {problem?.content ?? problem?.text ?? msg.common.errors.readFailed}
        </Notice>
      </Placeholder>
    )
  }
  if (!query.data)
    return (
      <Placeholder title={title}>
        <Notice type="warning">{M.missing}</Notice>
      </Placeholder>
    )
  const initial = query.data.draft
  if (!initial)
    return (
      <Placeholder title={title}>
        <Notice type="error">{M.original}</Notice>
      </Placeholder>
    )
  return <ItemForm {...props} initial={initial} version={query.data.version} />
}

function ItemForm({
  env,
  id,
  scope,
  initial,
  canRead,
  version,
}: Context & { initial?: Draft; version?: string | number }) {
  const navigate = useNavigate()
  const close = useClose()
  const [sp] = useSearchParams()
  const [original] = useState(initial)
  // 从列表的某个标签下新建时，带上这个标签；“全部”和“默认”不预选
  const [preset] = useState(() => {
    const label = id ? null : sp.get('label')
    return label && label !== 'default' ? label : undefined
  })
  const labels = useQuery({
    queryKey: [...configKeys.labels(env), 'form', scope],
    queryFn: ({ signal }) =>
      api.get<{ items: ConfigLabel[] }>(envApi(env, '/config-center/labels'), { signal }),
    enabled: canRead,
    gcTime: 0,
  })
  // 历史只取下一个修订号。切换主体或环境即中止旧读取。
  const history = useQuery({
    queryKey: [...configKeys.history(env, id ?? ''), 'form', scope],
    queryFn: async ({ signal }) => {
      const { items } = await api.get<{ items: ConfigItemRevision[] }>(
        envApi(env, '/config-center/items/' + enc(id ?? '') + '/history'),
        { signal },
      )
      return (items[0]?.revision ?? 0) + 1
    },
    enabled: !!id && typeof version !== 'number',
    gcTime: 0,
  })
  const [form] = Form.useForm<Draft>()
  const save = useItemSave({ form, scope, id, env, original, initial, version, canRead })

  const sensitive = Form.useWatch('sensitive', form) ?? original?.sensitive ?? false
  const selected = Form.useWatch('labelId', form)
  const selectedLabel =
    selected ?? (form.isFieldTouched('labelId') ? undefined : (original?.labelId ?? preset))
  const options = (Array.isArray(labels.data?.items) ? labels.data.items : [])
    .filter((l) => typeof l?.id === 'string' && !!l.id && l.id !== 'default' && !!trim(l.name))
    .map((l) => ({ value: l.id, label: l.name }))
  if (selectedLabel && !options.some((l) => l.value === selectedLabel))
    options.push({ value: selectedLabel, label: M.unknownLabel })
  const labelName = (value?: string) =>
    !value
      ? T.items.defaultGroup
      : (options.find((o) => o.value === value)?.label ?? M.unknownLabel)
  const nextRev = typeof version === 'number' ? version + 1 : history.data
  const keep = sensitive && original?.sensitive
  const valueHint = keep
    ? F.valueKeep
    : sensitive
      ? original
        ? M.toSecret
        : M.newSecret
      : original?.sensitive
        ? M.toPlain
        : undefined
  const enter = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.nativeEvent.isComposing) return
    e.preventDefault()
    if (!e.repeat && !save.busy && !save.locked) form.submit()
  }
  const latest = save.latest
  const disabled = save.busy || save.locked
  return (
    <FormModal
      open
      title={id ? F.editTitle(original?.key ?? '') : F.newTitle}
      // 结果不确定或被拒绝后只能回列表核对，不能再提交
      onClose={() =>
        save.locked ? void navigate(envHref(env, canRead ? 'config/items' : 'home')) : close()
      }
      onSubmit={() => form.submit()}
      submitting={save.busy}
      submitText={save.action}
      readOnly={save.locked}
      cancelText={save.locked ? M.back : undefined}
      extraFooter={
        save.inspect && (
          <Button variant="outline" loading={save.busy} onClick={save.inspect}>
            {M.inspect}
          </Button>
        )
      }
    >
      {save.notice && (
        <div ref={save.alert} tabIndex={-1}>
          <Notice type="error">{save.notice}</Notice>
        </div>
      )}
      {labels.error && (
        <Notice
          type="warning"
          action={
            <Button variant="outline" onClick={() => void labels.refetch()}>
              {msg.common.retry}
            </Button>
          }
        >
          {M.labelsFailed}
        </Notice>
      )}
      <Form
        form={form}
        initialValues={
          original ?? {
            key: '',
            value: '',
            description: '',
            sensitive: false,
            secretValue: '',
            labelId: preset,
          }
        }
        disabled={disabled}
        onFinish={save.submit}
        onValuesChange={save.change}
        scrollToFirstError={{ focus: true, block: 'center' }}
        validateTrigger="onBlur"
      >
        <Form.Item
          name="key"
          label={F.key}
          required
          rules={[
            {
              validator: (_, v) => {
                const error = keyError(v)
                return error ? Promise.reject(new Error(error)) : Promise.resolve()
              },
            },
          ]}
        >
          <Input placeholder={F.keyPlaceholder} spellCheck={false} onEnter={enter} />
        </Form.Item>
        <Form.Item
          name="labelId"
          label={F.group}
          extra={save.hasError('labelId') ? undefined : canRead ? F.groupHint : M.noLabels}
        >
          <Select
            clearable
            searchable
            loading={labels.isLoading}
            options={options}
            disabled={disabled || !canRead}
            placeholder={T.items.defaultGroup}
          />
        </Form.Item>
        <Form.Item
          name="sensitive"
          label={F.sensitive}
          valuePropName="checked"
          extra={save.hasError('sensitive') ? undefined : keep ? M.secret : F.sensitiveHint}
        >
          <Switch />
        </Form.Item>
        {sensitive ? (
          <Form.Item
            key="secretValue"
            name="secretValue"
            label={F.value}
            preserve={false}
            extra={save.hasError('secretValue') ? undefined : valueHint}
          >
            <Input type="password" autoComplete="new-password" spellCheck={false} onEnter={enter} />
          </Form.Item>
        ) : (
          <Form.Item
            key="value"
            name="value"
            label={F.value}
            extra={save.hasError('value') ? undefined : valueHint}
          >
            <Input spellCheck={false} onEnter={enter} />
          </Form.Item>
        )}
        <Form.Item name="description" label={F.description}>
          <Textarea autoResize={{ minRows: 2, maxRows: 5 }} />
        </Form.Item>
      </Form>
      <Hint>{id && nextRev ? F.revisionOf(T.itemDetail.revision(nextRev)) : F.summaryHint}</Hint>
      {latest && (
        <>
          <SectionTitle>{M.latest}</SectionTitle>
          <DescriptionList
            columns={1}
            items={[
              { label: F.key, value: <Mono>{latest.key}</Mono> },
              { label: F.group, value: labelName(latest.labelId) },
              {
                label: T.items.cols.attrs,
                value: latest.sensitive ? T.items.encrypted : T.items.plain,
              },
              { label: F.value, value: latest.sensitive ? T.items.secretMask : latest.value },
              { label: F.description, value: latest.description },
            ]}
          />
        </>
      )}
    </FormModal>
  )
}
