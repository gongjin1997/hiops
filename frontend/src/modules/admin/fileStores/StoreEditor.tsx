// 登记、编辑一个对象存储。
import type { FileStoreEntry } from '@/api/schema'
import { msg } from '@/i18n'
import { useEnvironments } from '@/lib/env'
import { saveStore, storeKeys } from './api'
import L from './messages.json'
import { Form, FormEditor, Input, PasswordInput, Select } from '@/kit'

interface Values {
  purpose: 'artifacts' | 'collect'
  envId?: string
  name: string
  endpoint: string
  bucket: string
  region: string
  accessKey: string
  secretKey: string
}

const required = (label: string) => ({
  required: true,
  whitespace: true,
  message: msg.common.fieldRequired(label),
})
/** 服务端按 config.endpoint、credentials.accessKey 报错，表单是平的；整份凭据的错误标在第一项。 */
const fieldOf = (field: string) =>
  field === 'credentials' ? 'accessKey' : field.replace(/^(config|credentials)\./, '')

export function StoreEditor({ record, onClose }: { record?: FileStoreEntry; onClose: () => void }) {
  const envs = useEnvironments()
  const [form] = Form.useForm<Values>()
  const initialPurpose = record?.envId ? 'collect' : 'artifacts'
  const purpose = Form.useWatch('purpose', form) ?? initialPurpose
  const endpoint = Form.useWatch('endpoint', form)
  // 凭据只发给当初登记的地址：新登记或者换了地址，都要重新填
  const fresh = !record || (endpoint !== undefined && endpoint.trim() !== record.config.endpoint)
  return (
    <FormEditor
      title={record ? L.edit : L.add}
      submitText={record ? msg.common.save : msg.common.register}
      form={form}
      initial={{
        purpose: initialPurpose,
        envId: record?.envId,
        name: record?.name ?? '',
        endpoint: record?.config.endpoint ?? '',
        bucket: record?.config.bucket ?? '',
        region: record?.config.region ?? '',
        accessKey: '',
        secretKey: '',
      }}
      save={(v) => {
        const [accessKey, secretKey] = [v.accessKey.trim(), v.secretKey.trim()]
        return saveStore(record, {
          envId: v.purpose === 'artifacts' ? '' : (record?.envId ?? v.envId ?? ''),
          forArtifacts: v.purpose === 'artifacts' || undefined,
          name: v.name.trim(),
          config: { endpoint: v.endpoint.trim(), bucket: v.bucket.trim(), region: v.region.trim() },
          credentials: accessKey || secretKey ? { accessKey, secretKey } : undefined,
          revision: record?.revision,
        })
      }}
      saved={msg.admin.common.saved}
      fieldMap={fieldOf}
      invalidate={[storeKeys.list]}
      onClose={onClose}
    >
      <Form.Item
        name="purpose"
        label={L.purpose}
        extra={purpose === 'artifacts' ? L.versioning : L.collectHint}
      >
        <Select
          disabled={!!record}
          options={[
            { value: 'artifacts', label: L.platform },
            { value: 'collect', label: L.collection },
          ]}
        />
      </Form.Item>
      {purpose === 'collect' && (
        <Form.Item name="envId" label={L.env} rules={[{ required: true, message: L.envHint }]}>
          <Select
            options={(envs.data ?? []).map((env) => ({ value: env.id, label: env.name }))}
            placeholder={L.envHint}
            disabled={!!record}
          />
        </Form.Item>
      )}
      <Form.Item name="name" label={L.name} rules={[required(L.name)]}>
        <Input autoComplete="off" maxLength={128} />
      </Form.Item>
      <Form.Item name="endpoint" label={L.endpoint} rules={[required(L.endpoint)]}>
        <Input placeholder={L.endpointExample} autoComplete="off" />
      </Form.Item>
      <Form.Item name="bucket" label={L.bucket} rules={[required(L.bucket)]}>
        <Input autoComplete="off" />
      </Form.Item>
      <Form.Item name="region" label={L.region} extra={L.regionHint}>
        <Input autoComplete="off" />
      </Form.Item>
      <Form.Item
        name="accessKey"
        label={L.accessKey}
        rules={fresh ? [required(L.accessKey)] : []}
        extra={fresh ? L.renew : L.keep}
      >
        <Input autoComplete="off" />
      </Form.Item>
      <Form.Item name="secretKey" label={L.secretKey} rules={fresh ? [required(L.secretKey)] : []}>
        <PasswordInput autoComplete="new-password" />
      </Form.Item>
    </FormEditor>
  )
}
