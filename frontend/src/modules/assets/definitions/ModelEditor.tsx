// 自定义资产模型的编辑。内置模型由系统维护，没有编辑入口。
import { msg } from '@/i18n'
import { ComboInput, Form, FormEditor, Input, Textarea } from '@/kit'
import { type AssetModel, type AssetModelInput, assetKeys, saveModel } from '../api'

const M = msg.assets.models

export function ModelEditor({
  env,
  record,
  groups,
  onClose,
}: {
  env: string
  record?: AssetModel
  /** 已有的分组，方便选成一样的 */
  groups: string[]
  onClose: () => void
}) {
  const [form] = Form.useForm<AssetModelInput>()
  return (
    <FormEditor
      as="modal"
      title={record ? M.editTitle : M.addTitle}
      form={form}
      initial={{
        name: record?.name ?? '',
        code: record?.code ?? '',
        groupName: record?.groupName ?? '',
        description: record?.description ?? '',
      }}
      save={(v) =>
        saveModel(env, record?.id, {
          name: v.name.trim(),
          code: v.code.trim(),
          groupName: v.groupName.trim(),
          description: v.description.trim(),
        })
      }
      saved={M.saved}
      invalidate={[assetKeys.models(env)]}
      onClose={onClose}
    >
      <Form.Item
        name="name"
        label={M.name}
        rules={[{ required: true, whitespace: true, message: M.required(M.name) }]}
      >
        <Input autoFocus />
      </Form.Item>
      <Form.Item
        name="code"
        label={M.code}
        extra={M.codeHelp}
        rules={[
          { required: true, whitespace: true, message: M.required(M.code) },
          { pattern: /^\s*[A-Za-z][A-Za-z0-9_]*\s*$/, message: M.invalidCode },
        ]}
      >
        <Input spellCheck={false} readOnly={!!record} />
      </Form.Item>
      <Form.Item name="groupName" label={M.group}>
        <ComboInput options={groups.map((g) => ({ value: g, label: g }))} />
      </Form.Item>
      <Form.Item name="description" label={M.description}>
        <Textarea rows={3} />
      </Form.Item>
    </FormEditor>
  )
}
