// 登记使用：写明用途，这台主机就归到自己名下，用完归还。
import { msg } from '@/i18n'
import { Form, FormEditor, Textarea } from '@/kit'
import { assetKeys, type Host, startHostUse } from '../api'

const U = msg.assets.hostDetail.usage

export function UseModal({ env, host, onClose }: { env: string; host: Host; onClose: () => void }) {
  const [form] = Form.useForm<{ purpose: string }>()
  return (
    <FormEditor
      as="modal"
      title={U.registerTitle(host.hostName)}
      submitText={U.register}
      form={form}
      initial={{ purpose: '' }}
      save={({ purpose }) => startHostUse(env, host.id, purpose.trim())}
      saved={U.registered}
      invalidate={[assetKeys.all(env)]}
      onClose={onClose}
    >
      <Form.Item
        name="purpose"
        label={U.purpose}
        rules={[{ required: true, whitespace: true, message: U.purposeRequired }]}
      >
        <Textarea autoFocus rows={3} maxLength={500} placeholder={U.purposePlaceholder} />
      </Form.Item>
    </FormEditor>
  )
}
