// 进程登记的编辑。关联主机记编号，主机改名以后不会断。
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import { msg } from '@/i18n'
import { Form, FormEditor, Input, NumberInput } from '@/kit'
import { assetKeys, type ProcessDef, type ProcessInput, saveProcess } from '../api'

const P = msg.assets.processes

export function ProcessEditor({
  env,
  record,
  onClose,
}: {
  env: string
  record?: ProcessDef
  onClose: () => void
}) {
  const [form] = Form.useForm<ProcessInput>()
  return (
    <FormEditor
      title={record ? P.editTitle(record.name) : P.add}
      submitText={record ? msg.common.save : msg.common.create}
      form={form}
      initial={{
        name: record?.name ?? '',
        processName: record?.processName ?? '',
        port: record?.port || undefined,
        workDir: record?.workDir ?? '',
        hostIds: record?.hosts.map((h) => h.id) ?? [],
      }}
      saved={P.saved}
      invalidate={[assetKeys.processes(env)]}
      onClose={onClose}
      save={(v) =>
        saveProcess(env, record?.id, {
          name: v.name.trim(),
          processName: v.processName.trim(),
          port: v.port ?? 0,
          workDir: v.workDir.trim(),
          hostIds: v.hostIds,
        })
      }
    >
      <Form.Item
        name="name"
        label={P.name}
        rules={[{ required: true, whitespace: true, message: P.required }]}
      >
        <Input autoFocus={!record} />
      </Form.Item>
      <Form.Item name="processName" label={P.process} extra={P.processHelp}>
        <Input spellCheck={false} />
      </Form.Item>
      <Form.Item
        name="port"
        label={P.port}
        rules={[{ type: 'integer', min: 1, max: 65535, message: P.portRange }]}
      >
        <NumberInput clampOnBlur={false} />
      </Form.Item>
      <Form.Item name="workDir" label={P.dir}>
        <Input spellCheck={false} />
      </Form.Item>
      <Form.Item name="hostIds" label={P.hosts}>
        <HostPicker env={env} />
      </Form.Item>
    </FormEditor>
  )
}
