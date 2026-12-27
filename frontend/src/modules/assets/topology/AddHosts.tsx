// 把主机归到一个业务节点。已经归在别处的会移过来。
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import { msg } from '@/i18n'
import { Form, FormEditor, Hint } from '@/kit'
import { assetKeys, assignHosts, HOST_BATCH_MAX } from '../api'

const B = msg.assets.topology.business

export function AddHosts({
  env,
  node,
  onClose,
}: {
  env: string
  node: { id: string; name: string }
  onClose: () => void
}) {
  const [form] = Form.useForm<{ hostIds: string[] }>()
  return (
    <FormEditor
      as="modal"
      title={B.addHostsTitle(node.name)}
      submitText={B.addHosts}
      form={form}
      initial={{ hostIds: [] }}
      save={({ hostIds }) => assignHosts(env, hostIds, { topologyNodeId: node.id })}
      saved={(r) => B.addHostsDone(r.changed, node.name)}
      invalidate={[assetKeys.all(env)]}
      onClose={onClose}
    >
      <Hint>{B.addHostsHelp}</Hint>
      <Form.Item
        name="hostIds"
        label={B.facts.hosts}
        className="mt-3"
        rules={[
          { required: true, type: 'array', min: 1, message: B.addHostsNone },
          { type: 'array', max: HOST_BATCH_MAX, message: B.addHostsMax(HOST_BATCH_MAX) },
        ]}
      >
        <HostPicker env={env} />
      </Form.Item>
    </FormEditor>
  )
}
