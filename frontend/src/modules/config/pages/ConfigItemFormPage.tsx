// 配置项表单（页面设计「配置中心」）：5 个字段，用对话框。地址 config/items/new、config/items/{id}/edit 盖在打开它的页面上；
// 直接打开地址时，新建下面是列表，编辑下面是详情。敏感放在值前面，因为它决定值用哪种输入框。
import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { ConfigItem } from '@/api/schema'
import { msg } from '@/i18n'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { configCenterKey, configLabelsQuery } from '@/lib/query/config'
import { useLocation, useParams, useSearchParams } from '@/lib/router'
import { configApi, useConfigItem } from '../api'
import {
  ErrorState,
  Form,
  FormEditor,
  FormModal,
  Input,
  Loading,
  Select,
  Switch,
  Textarea,
  useCloseOverlay,
} from '@/kit'

const T = msg.config
const F = T.itemForm

interface Values {
  key: string
  labelId?: string
  sensitive: boolean
  value?: string
  description?: string
}

export function ConfigItemFormPage() {
  const { id } = useParams()
  const env = useRequiredEnvId()
  const { search } = useLocation()
  const close = useCloseOverlay(
    envHref(env, id ? 'config/items/' + encodeURIComponent(id) : 'config/items' + search),
  )
  if (id) return <EditItem key={JSON.stringify([env, id])} env={env} id={id} onClose={close} />
  return <ItemEditor key={env} env={env} onClose={close} />
}

function EditItem({ env, id, onClose }: { env: string; id: string; onClose: () => void }) {
  const query = useConfigItem(env, id)
  // 只在首次成功读取后建立草稿。后台刷新不能替换本次编辑的修订号和初值。
  const [draft, setDraft] = useState<ConfigItem>()
  if (draft) return <ItemEditor env={env} item={draft} onClose={onClose} />
  if (query.data && query.isFetchedAfterMount && !query.isError) setDraft(query.data)
  return (
    <FormModal open readOnly title={T.itemDetail.edit} onClose={onClose} onSubmit={onClose}>
      {query.isError ? (
        <ErrorState compact error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <Loading label={msg.common.loading} />
      )}
    </FormModal>
  )
}

function ItemEditor({
  env,
  item,
  onClose,
}: {
  env: string
  item?: ConfigItem
  onClose: () => void
}) {
  const [params] = useSearchParams()
  // 从某个标签下新建时带上这个标签；“全部”和“默认标签”不带
  const preset = params.get('label')
  const labels = useQuery(configLabelsQuery(env))
  const [form] = Form.useForm<Values>()
  const sensitive = Form.useWatch('sensitive', form) ?? item?.sensitive ?? false
  // 已经加密的值这里看不到，不填就是不改；普通和敏感之间切换时必须重新填
  const keep = sensitive && !!item?.sensitive
  const needed = sensitive !== (item?.sensitive ?? false)
  const save = ({ value, ...rest }: Values) => {
    const body = { ...rest, value: keep ? value || undefined : (value ?? '') }
    return item
      ? configApi.updateItem(env, item.id, { ...body, revision: item.revision })
      : configApi.createItem(env, body)
  }
  return (
    <FormEditor<Values>
      as="modal"
      title={item ? F.editTitle(item.key) : T.items.create}
      submitText={item ? msg.common.save : msg.common.create}
      form={form}
      initial={
        item
          ? {
              key: item.key,
              labelId: item.labelId || undefined,
              sensitive: item.sensitive,
              value: item.value,
              description: item.description,
            }
          : { sensitive: false, labelId: preset && preset !== 'default' ? preset : undefined }
      }
      save={save}
      saved={T.items.saved}
      invalidate={[configCenterKey(env)]}
      onClose={onClose}
    >
      <Form.Item
        name="key"
        label={F.key}
        rules={[{ required: true, whitespace: true, message: F.keyRequired }]}
      >
        <Input placeholder={F.keyPlaceholder} spellCheck={false} />
      </Form.Item>
      <Form.Item name="labelId" label={F.group}>
        <Select
          clearable
          searchable
          loading={labels.isLoading}
          options={labels.data?.items.map((l) => ({ value: l.id, label: l.name }))}
          placeholder={T.items.defaultGroup}
        />
      </Form.Item>
      <Form.Item
        name="sensitive"
        label={F.sensitive}
        valuePropName="checked"
        extra={F.sensitiveHint}
      >
        {/* 关掉敏感时清掉已填的值，免得密码变成明文显示 */}
        <Switch onChange={(on) => on || form.setFieldValue('value', undefined)} />
      </Form.Item>
      <Form.Item
        name="value"
        label={F.value}
        required={needed}
        dependencies={['sensitive']}
        rules={[{ required: needed, message: F.valueRequired }]}
        extra={keep ? F.valueKeep : undefined}
      >
        {sensitive ? (
          <Input type="password" autoComplete="new-password" spellCheck={false} />
        ) : (
          <Textarea autoResize={{ minRows: 1, maxRows: 8 }} spellCheck={false} />
        )}
      </Form.Item>
      <Form.Item name="description" label={F.description}>
        <Textarea autoResize={{ minRows: 2, maxRows: 5 }} />
      </Form.Item>
    </FormEditor>
  )
}
